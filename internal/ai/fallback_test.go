package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// chatServer is a fake OpenAI-compatible endpoint returning a fixed status; on
// 200 it echoes the user's content back. It counts how many times it was hit.
func chatServer(t *testing.T, status int) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":{"message":"status %d"}}`, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestCleanStickyFallback(t *testing.T) {
	bad, badHits := chatServer(t, http.StatusTooManyRequests) // 429
	good, goodHits := chatServer(t, http.StatusOK)

	c := NewCleaner([]Endpoint{
		{Name: "bad", BaseURL: bad.URL, Model: "m", ChunkSize: 40},
		{Name: "good", BaseURL: good.URL, Model: "m", ChunkSize: 40},
	}, "", 5*time.Second)

	// Text long enough to split into several chunks.
	text := strings.TrimSpace(strings.Repeat("This is a sentence. ", 12))
	if c.ChunkCount(text) < 3 {
		t.Fatalf("expected multiple chunks, got %d", c.ChunkCount(text))
	}

	out, err := c.Clean(context.Background(), text, "en")
	if err != nil {
		t.Fatalf("Clean: %v", err)
	}
	if strings.TrimSpace(out) == "" {
		t.Fatal("empty output")
	}
	// Sticky: the bad endpoint is tried once, then abandoned for all remaining
	// chunks; the good endpoint handles every chunk.
	if got := atomic.LoadInt32(badHits); got != 1 {
		t.Errorf("bad endpoint hits = %d, want 1 (sticky)", got)
	}
	if got, want := atomic.LoadInt32(goodHits), int32(c.ChunkCount(text)); got != want {
		t.Errorf("good endpoint hits = %d, want %d", got, want)
	}
}

// modelNotFoundServer mimics a provider that no longer has the requested model:
// it returns 404 with a model_not_found body.
func modelNotFoundServer(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Model m does not exist","code":"model_not_found"}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestCleanFallbackOn404(t *testing.T) {
	bad, badHits := modelNotFoundServer(t) // 404: model removed/renamed
	good, goodHits := chatServer(t, http.StatusOK)

	c := NewCleaner([]Endpoint{
		{Name: "bad", BaseURL: bad.URL, Model: "m"},
		{Name: "good", BaseURL: good.URL, Model: "m"},
	}, "", 5*time.Second)

	out, err := c.Clean(context.Background(), "Short text.", "en")
	if err != nil {
		t.Fatalf("Clean: %v (404 should fall back, not fail)", err)
	}
	if strings.TrimSpace(out) == "" {
		t.Fatal("empty output")
	}
	if got := atomic.LoadInt32(badHits); got != 1 {
		t.Errorf("bad endpoint hits = %d, want 1", got)
	}
	if got := atomic.LoadInt32(goodHits); got != 1 {
		t.Errorf("good endpoint hits = %d, want 1 (fallback handled the chunk)", got)
	}
}

func TestIsModelNotFound(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&apiError{status: 404, body: `{"code":"model_not_found"}`}, true},
		{&apiError{status: 404, body: `{"message":"Model x does not exist"}`}, true},
		{&apiError{status: 404, body: "not found"}, false}, // bare 404, no model hint
		{&apiError{status: 429, body: "model rate limited"}, false},
	}
	for i, tc := range cases {
		if got := isModelNotFound(tc.err); got != tc.want {
			t.Errorf("case %d: isModelNotFound = %v, want %v", i, got, tc.want)
		}
	}
}

func TestCleanNoFallbackOn400(t *testing.T) {
	bad, badHits := chatServer(t, http.StatusBadRequest) // 400: our fault
	next, nextHits := chatServer(t, http.StatusOK)

	c := NewCleaner([]Endpoint{
		{Name: "bad", BaseURL: bad.URL, Model: "m"},
		{Name: "next", BaseURL: next.URL, Model: "m"},
	}, "", 5*time.Second)

	if _, err := c.Clean(context.Background(), "Short text.", "en"); err == nil {
		t.Fatal("expected error on 400")
	}
	if got := atomic.LoadInt32(badHits); got != 1 {
		t.Errorf("bad endpoint hits = %d, want 1", got)
	}
	// A 400 is not recoverable, so the next provider must not be tried.
	if got := atomic.LoadInt32(nextHits); got != 0 {
		t.Errorf("next endpoint hits = %d, want 0 (no fallback on 400)", got)
	}
}

// flakyRateLimitServer returns 429 (with the given Retry-After header) for its
// first failN hits, then 200. It counts total hits.
func flakyRateLimitServer(t *testing.T, failN int, retryAfter string) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&hits, 1)
		if int(n) <= failN {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"Requests per minute limit exceeded"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// noSleep makes a throttled endpoint's limiter wait instantly, recording each
// requested delay so tests can assert on retry pacing without real time passing.
func noSleep(ep Endpoint) *[]time.Duration {
	var slept []time.Duration
	ep.limiter.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	return &slept
}

func TestCleanRetriesSameEndpointOn429(t *testing.T) {
	// A throttled (per-minute) endpoint that 429s once, then succeeds: the chunk
	// must wait and retry the SAME endpoint rather than fall back.
	srv, hits := flakyRateLimitServer(t, 1, "2")

	c := NewCleaner([]Endpoint{
		{Name: "cerebras", BaseURL: srv.URL, Model: "m", RequestsPerMinute: 5},
	}, "", 5*time.Second)
	slept := noSleep(c.Endpoints[0])

	out, err := c.Clean(context.Background(), "Short text.", "en")
	if err != nil {
		t.Fatalf("Clean: %v (429 on a throttled endpoint should retry, not fail)", err)
	}
	if strings.TrimSpace(out) == "" {
		t.Fatal("empty output")
	}
	if got := atomic.LoadInt32(hits); got != 2 {
		t.Errorf("endpoint hits = %d, want 2 (one 429 + one success)", got)
	}
	if len(*slept) != 1 || (*slept)[0] != 2*time.Second {
		t.Errorf("waits = %v, want one 2s wait honoring Retry-After", *slept)
	}
}

func TestCleanFallsBackOnLongRetryAfter(t *testing.T) {
	// A 429 whose Retry-After exceeds the cap signals an hourly/daily quota, not
	// a per-minute limit: fall back to the next provider instead of stalling.
	bad, badHits := flakyRateLimitServer(t, 1, "99999")
	good, goodHits := chatServer(t, http.StatusOK)

	c := NewCleaner([]Endpoint{
		{Name: "cerebras", BaseURL: bad.URL, Model: "m", RequestsPerMinute: 5},
		{Name: "good", BaseURL: good.URL, Model: "m"},
	}, "", 5*time.Second)
	slept := noSleep(c.Endpoints[0])

	out, err := c.Clean(context.Background(), "Short text.", "en")
	if err != nil {
		t.Fatalf("Clean: %v", err)
	}
	if strings.TrimSpace(out) == "" {
		t.Fatal("empty output")
	}
	if got := atomic.LoadInt32(badHits); got != 1 {
		t.Errorf("bad endpoint hits = %d, want 1 (no retry on long Retry-After)", got)
	}
	if got := atomic.LoadInt32(goodHits); got != 1 {
		t.Errorf("good endpoint hits = %d, want 1 (fallback handled the chunk)", got)
	}
	if len(*slept) != 0 {
		t.Errorf("waits = %v, want none (long limit falls back immediately)", *slept)
	}
}

func TestCleanAllExhausted(t *testing.T) {
	a, _ := chatServer(t, http.StatusInternalServerError)
	b, _ := chatServer(t, http.StatusServiceUnavailable)

	c := NewCleaner([]Endpoint{
		{Name: "a", BaseURL: a.URL, Model: "m"},
		{Name: "b", BaseURL: b.URL, Model: "m"},
	}, "", 5*time.Second)

	_, err := c.Clean(context.Background(), "Short text.", "en")
	if err == nil {
		t.Fatal("expected error when all providers fail")
	}
	if !strings.Contains(err.Error(), "исчерпаны") {
		t.Errorf("error = %v, want mention of 'исчерпаны'", err)
	}
}
