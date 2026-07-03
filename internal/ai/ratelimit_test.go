package ai

import (
	"context"
	"testing"
	"time"
)

// newTestLimiter returns a limiter driven by a fake clock: sleep advances the
// clock (simulating time passing) and records each wait so tests can assert on
// throttling without real delays.
func newTestLimiter(limit int, window time.Duration) (*rateLimiter, *[]time.Duration) {
	clock := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	var slept []time.Duration
	rl := &rateLimiter{
		name:   "test",
		limit:  limit,
		window: window,
		now:    func() time.Time { return clock },
		sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			clock = clock.Add(d)
			return nil
		},
	}
	return rl, &slept
}

func TestRateLimiterAllowsUpToLimitWithoutWaiting(t *testing.T) {
	rl, slept := newTestLimiter(5, time.Minute)
	for i := 0; i < 5; i++ {
		if err := rl.acquire(context.Background()); err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
	}
	if len(*slept) != 0 {
		t.Fatalf("expected no waiting within limit, slept %v", *slept)
	}
}

func TestRateLimiterWaitsWhenWindowFull(t *testing.T) {
	rl, slept := newTestLimiter(5, time.Minute)
	// All 5 events land at t0 (clock frozen); the 6th must wait a full window
	// for the oldest to age out.
	for i := 0; i < 6; i++ {
		if err := rl.acquire(context.Background()); err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
	}
	if len(*slept) != 1 {
		t.Fatalf("expected exactly one wait, got %v", *slept)
	}
	if got := (*slept)[0]; got != time.Minute {
		t.Fatalf("expected to wait a full window (%s), waited %s", time.Minute, got)
	}
}

func TestRateLimiterNoWaitAfterWindowElapses(t *testing.T) {
	rl, slept := newTestLimiter(2, time.Minute)
	// Fill the window, then advance the clock past it: the next acquire should
	// find the old events expired and proceed without waiting.
	if err := rl.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := rl.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	rl.now = func() time.Time {
		return time.Date(2026, 7, 2, 12, 2, 0, 0, time.UTC) // +2min
	}
	if err := rl.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*slept) != 0 {
		t.Fatalf("expected no wait after window elapsed, slept %v", *slept)
	}
}

func TestRateLimiterResetClearsWindow(t *testing.T) {
	rl, slept := newTestLimiter(2, time.Minute)
	// Fill the window, then reset (as after a confirmed server-side 429): the
	// next acquire should proceed immediately, without waiting.
	for i := 0; i < 2; i++ {
		if err := rl.acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	rl.reset()
	if err := rl.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*slept) != 0 {
		t.Fatalf("expected no wait after reset, slept %v", *slept)
	}
}

func TestParseRetryAfter(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"5", 5 * time.Second},
		{" 12 ", 12 * time.Second},
		{"0", 0},
		{"-3", 0},              // negative seconds: ignore
		{"soon", 0},            // unparseable
		{"Mon, 02 Jan 2000 00:00:00 GMT", 0}, // past date: already elapsed
	}
	for _, tc := range cases {
		if got := parseRetryAfter(tc.in); got != tc.want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestRateLimiterRespectsContextCancellation(t *testing.T) {
	rl, _ := newTestLimiter(1, time.Minute)
	// Make sleep report cancellation instead of advancing time.
	rl.sleep = func(ctx context.Context, _ time.Duration) error { return context.Canceled }
	if err := rl.acquire(context.Background()); err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	// Window is now full; the next acquire must wait, and sleep returns canceled.
	if err := rl.acquire(context.Background()); err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
