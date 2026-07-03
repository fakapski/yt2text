// Package ai cleans up subtitle text via an OpenAI-compatible chat completions
// API, chunking long transcripts so they fit within the model's context.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultChunkChars bounds the size of each transcript slice sent to the model
// when no explicit size is configured. It is deliberately conservative
// (~3-4k tokens) so it stays within the context window of virtually any
// OpenAI-compatible model. Smaller values suit slower or smaller models, since
// each request returns faster and is less likely to hit the timeout.
const DefaultChunkChars = 12000

// Endpoint describes one OpenAI-compatible provider in the fallback chain.
type Endpoint struct {
	Name        string
	BaseURL     string
	APIKey      string
	Model       string
	Temperature float64
	MaxTokens   int
	ChunkSize   int
	Headers     map[string]string

	// RequestsPerMinute, when >0, caps how many requests this endpoint may
	// issue per minute; the cleaner throttles (waiting when needed) to stay
	// under a provider's free-tier rate limit. 0 means no client-side limit.
	RequestsPerMinute int

	// limiter enforces RequestsPerMinute; set by NewCleaner, shared across all
	// chunks routed to this endpoint. nil when RequestsPerMinute is 0.
	limiter *rateLimiter
}

// Cleaner improves subtitle readability via one or more OpenAI-compatible
// endpoints, chunking long transcripts and falling back to the next endpoint
// when one is unavailable or rate-limited.
type Cleaner struct {
	Endpoints    []Endpoint
	SystemPrompt string
	HTTP         *http.Client
}

// NewCleaner builds a Cleaner over an ordered list of endpoints (tried in order
// on failure). timeout is applied per HTTP request. Blank ChunkSize/MaxTokens
// on an endpoint are derived from DefaultChunkChars.
func NewCleaner(endpoints []Endpoint, systemPrompt string, timeout time.Duration) *Cleaner {
	eps := make([]Endpoint, len(endpoints))
	for i, ep := range endpoints {
		ep.BaseURL = strings.TrimRight(ep.BaseURL, "/")
		if ep.ChunkSize <= 0 {
			ep.ChunkSize = DefaultChunkChars
		}
		if ep.MaxTokens <= 0 {
			// A beautified chunk is ~as long as its input; allow generous
			// headroom while still bounding runaway/looping output.
			ep.MaxTokens = ep.ChunkSize
		}
		if ep.RequestsPerMinute > 0 {
			ep.limiter = newRateLimiter(ep.Name, ep.RequestsPerMinute, rateLimitWindow)
		}
		eps[i] = ep
	}
	return &Cleaner{
		Endpoints:    eps,
		SystemPrompt: systemPrompt,
		HTTP:         &http.Client{Timeout: timeout},
	}
}

// chunkSize is the transcript split size: the smallest across all endpoints, so
// every chunk fits whichever provider ends up handling it after a fallback.
func (c *Cleaner) chunkSize() int {
	size := 0
	for _, ep := range c.Endpoints {
		if size == 0 || ep.ChunkSize < size {
			size = ep.ChunkSize
		}
	}
	if size <= 0 {
		size = DefaultChunkChars
	}
	return size
}

// ChunkCount reports how many chunks the given text would be split into.
func (c *Cleaner) ChunkCount(text string) int {
	return len(Chunk(text, c.chunkSize()))
}

// Clean improves the readability of the whole transcript, processing it in
// chunks and stitching the results back together. lang is the two-letter
// language code of the subtitles, used to steer the model's output language.
//
// Fallback is per-chunk and "sticky": on a recoverable failure it advances to
// the next endpoint and stays there for the remaining chunks (never retrying an
// already-failed provider), so partial progress is never thrown away.
func (c *Cleaner) Clean(ctx context.Context, text, lang string) (string, error) {
	chunks := Chunk(text, c.chunkSize())
	system := c.systemPromptFor(lang)

	parts := make([]string, 0, len(chunks))
	idx := 0
	for i, chunk := range chunks {
		if len(chunks) > 1 {
			fmt.Fprintf(os.Stderr, "  часть %d/%d (через %s)…\n", i+1, len(chunks), c.Endpoints[idx].Name)
		}
		out, next, err := c.completeWithFallback(ctx, idx, system, chunk)
		if err != nil {
			return "", fmt.Errorf("обработка части %d/%d: %w", i+1, len(chunks), err)
		}
		idx = next
		parts = append(parts, strings.TrimSpace(out))
	}
	return strings.Join(parts, "\n\n"), nil
}

// completeWithFallback tries endpoints starting at start, advancing on
// recoverable errors. It returns the completion and the index of the endpoint
// that succeeded (so the caller can stick with it).
func (c *Cleaner) completeWithFallback(ctx context.Context, start int, system, user string) (string, int, error) {
	var lastErr error
	for idx := start; idx < len(c.Endpoints); idx++ {
		ep := c.Endpoints[idx]
		out, err := c.completeRetrying(ctx, ep, system, user)
		if err == nil {
			return out, idx, nil
		}
		lastErr = fmt.Errorf("провайдер %s: %w", ep.Name, err)
		if !shouldFallback(err) {
			return "", idx, lastErr
		}
		logProviderFailure(ep, err, idx+1 < len(c.Endpoints))
	}
	return "", start, fmt.Errorf("все провайдеры исчерпаны: %w", lastErr)
}

const (
	// maxRateLimitRetries bounds how many times a single chunk waits out a
	// server-side per-minute rate limit on one endpoint before giving up and
	// falling back, so a stuck quota can't loop forever.
	maxRateLimitRetries = 4
	// maxRateLimitWait caps how long we honor a 429's Retry-After before
	// treating the limit as non-transient (an hourly/daily quota) and letting
	// the caller fall back instead of stalling for minutes.
	maxRateLimitWait = 2 * time.Minute
)

// completeRetrying issues one completion, transparently waiting out a
// server-side per-minute rate limit (HTTP 429) and retrying the SAME endpoint,
// so a rate-limited chunk isn't needlessly handed to a fallback provider. It
// only does this for endpoints with client-side throttling enabled (those with
// a per-minute cap, i.e. Cerebras) and only for short, transient limits — a long
// Retry-After (an hourly/daily quota) is returned so the caller can fall back.
func (c *Cleaner) completeRetrying(ctx context.Context, ep Endpoint, system, user string) (string, error) {
	for attempt := 0; ; attempt++ {
		out, err := c.complete(ctx, ep, system, user)
		if err == nil {
			return out, nil
		}
		var ae *apiError
		if ep.limiter == nil || attempt >= maxRateLimitRetries ||
			!errors.As(err, &ae) || ae.status != http.StatusTooManyRequests {
			return "", err
		}
		wait := ae.retryAfter
		if wait <= 0 {
			wait = ep.limiter.window // no hint: assume a full window must pass.
		}
		if wait > maxRateLimitWait {
			return "", err // hourly/daily quota — let the caller fall back.
		}
		fmt.Fprintf(os.Stderr,
			"⏳ %s: сервер вернул 429 — жду %s и повторяю часть (попытка %d)…\n",
			ep.Name, wait.Round(time.Second), attempt+1)
		if err := ep.limiter.sleep(ctx, wait); err != nil {
			return "", err
		}
		ep.limiter.reset() // server window elapsed; realign our own counter.
	}
}

// logProviderFailure warns the user that a provider failed and states the next
// action, with a dedicated message when the model itself is missing.
func logProviderFailure(ep Endpoint, err error, hasNext bool) {
	switch {
	case isModelNotFound(err) && hasNext:
		fmt.Fprintf(os.Stderr, "⚠ %s: модель «%s» не найдена — пробую следующего провайдера…\n", ep.Name, ep.Model)
	case isModelNotFound(err):
		fmt.Fprintf(os.Stderr, "⚠ %s: модель «%s» не найдена. Укажите работающего провайдера и модель (--provider / --model или через `yt2text config`) и попробуйте снова.\n", ep.Name, ep.Model)
	case hasNext:
		fmt.Fprintf(os.Stderr, "⚠ %s недоступен (%v) — пробую следующего провайдера…\n", ep.Name, err)
	default:
		fmt.Fprintf(os.Stderr, "⚠ %s недоступен (%v). Укажите работающего провайдера и модель и попробуйте снова.\n", ep.Name, err)
	}
}

func (c *Cleaner) systemPromptFor(lang string) string {
	if strings.TrimSpace(c.SystemPrompt) != "" {
		return c.SystemPrompt
	}
	return "You are an editor that improves the readability of raw video " +
		"subtitles. Add correct punctuation, capitalization and paragraph " +
		"breaks, fix obvious transcription slips, and organize the text so it " +
		"reads like a well-formatted article. Strict rules: do NOT translate — " +
		"keep the original language (" + lang + "); do NOT summarize, shorten, " +
		"or omit anything; do NOT add facts, opinions, headings, or commentary. " +
		"Preserve the full meaning and all information. Output only the edited " +
		"text, with no preamble."
}

type chatRequest struct {
	Model       string        `json:"model"`
	Temperature float64       `json:"temperature"`
	MaxTokens   int           `json:"max_tokens,omitempty"`
	Messages    []chatMessage `json:"messages"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// apiError is a non-2xx HTTP response from a provider, carrying the status code
// so the fallback classifier can decide whether to try the next provider, and
// the parsed Retry-After hint (0 if absent) for pacing 429 retries.
type apiError struct {
	status     int
	body       string
	retryAfter time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("ответ API %d: %s", e.status, e.body)
}

// parseRetryAfter interprets an HTTP Retry-After header value, which is either a
// number of seconds or an HTTP date. It returns 0 when the header is absent or
// unparseable, or when the date is already in the past.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// shouldFallback reports whether err warrants trying the next provider.
// Transport failures (network, timeout) and transient/credential/not-found
// server responses (429, 5xx, 401, 403, 404) are recoverable by switching
// providers; a client request error (400/422) is our fault and would fail
// everywhere.
func shouldFallback(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) {
		switch {
		case ae.status == 429, ae.status >= 500:
			return true
		case ae.status == 401, ae.status == 403, ae.status == 402:
			return true // bad/exhausted key — a different provider may work
		case ae.status == 404:
			return true // renamed/removed model — another provider may have it
		case ae.status == 400, ae.status == 422:
			return false // malformed request; retrying elsewhere won't help
		default:
			return false
		}
	}
	// Non-HTTP errors (dial/DNS/TLS/timeout) are transport failures: fall back.
	return true
}

// isModelNotFound reports whether err is a 404 that names a missing model,
// so the caller can show a model-specific warning. A bare 404 without a
// model hint (e.g. a misconfigured base URL) is treated as a generic failure.
func isModelNotFound(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) && ae.status == 404 {
		b := strings.ToLower(ae.body)
		return strings.Contains(b, "model") || strings.Contains(b, "not_found") ||
			strings.Contains(b, "does not exist")
	}
	return false
}

func (c *Cleaner) complete(ctx context.Context, ep Endpoint, system, user string) (string, error) {
	// Throttle to the endpoint's per-minute request cap, if any, before issuing
	// the request (waiting when the window is full rather than getting a 429).
	if ep.limiter != nil {
		if err := ep.limiter.acquire(ctx); err != nil {
			return "", err
		}
	}

	reqBody := chatRequest{
		Model:       ep.Model,
		Temperature: ep.Temperature,
		MaxTokens:   ep.MaxTokens,
		Messages: []chatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
	}
	buf, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("кодирование запроса: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.BaseURL+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return "", fmt.Errorf("создание запроса: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if ep.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+ep.APIKey)
	}
	for k, v := range ep.Headers {
		req.Header.Set(k, v)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("вызов API: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", &apiError{
			status:     resp.StatusCode,
			body:       strings.TrimSpace(string(body)),
			retryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
	}

	var cr chatResponse
	if err := json.Unmarshal(body, &cr); err != nil {
		return "", fmt.Errorf("разбор ответа: %w", err)
	}
	if cr.Error != nil {
		return "", fmt.Errorf("ошибка API: %s", cr.Error.Message)
	}
	if len(cr.Choices) == 0 {
		return "", fmt.Errorf("пустой ответ API (нет вариантов)")
	}
	return cr.Choices[0].Message.Content, nil
}

// Chunk splits text into pieces no longer than limit characters, preferring to
// break on sentence boundaries and falling back to word boundaries. It never
// splits inside a word.
func Chunk(text string, limit int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if len([]rune(text)) <= limit {
		return []string{text}
	}

	sentences := splitSentences(text)
	var chunks []string
	var cur strings.Builder

	flush := func() {
		if cur.Len() > 0 {
			chunks = append(chunks, strings.TrimSpace(cur.String()))
			cur.Reset()
		}
	}

	for _, s := range sentences {
		// A single sentence longer than the limit is split on word boundaries.
		if runeLen(s) > limit {
			flush()
			chunks = append(chunks, splitLong(s, limit)...)
			continue
		}
		if cur.Len() > 0 && runeLen(cur.String())+1+runeLen(s) > limit {
			flush()
		}
		if cur.Len() > 0 {
			cur.WriteByte(' ')
		}
		cur.WriteString(s)
	}
	flush()
	return chunks
}

// splitSentences breaks text into sentences, keeping terminal punctuation.
func splitSentences(text string) []string {
	var sentences []string
	var cur strings.Builder
	runes := []rune(text)
	for i, r := range runes {
		cur.WriteRune(r)
		if r == '.' || r == '!' || r == '?' || r == '\n' {
			// Break only when followed by whitespace or end of text.
			if i+1 >= len(runes) || runes[i+1] == ' ' || runes[i+1] == '\n' {
				if s := strings.TrimSpace(cur.String()); s != "" {
					sentences = append(sentences, s)
				}
				cur.Reset()
			}
		}
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		sentences = append(sentences, s)
	}
	return sentences
}

// splitLong breaks an over-long sentence on word boundaries.
func splitLong(s string, limit int) []string {
	var chunks []string
	var cur strings.Builder
	for _, word := range strings.Fields(s) {
		if cur.Len() > 0 && runeLen(cur.String())+1+runeLen(word) > limit {
			chunks = append(chunks, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteByte(' ')
		}
		cur.WriteString(word)
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

func runeLen(s string) int { return len([]rune(s)) }
