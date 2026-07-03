package ai

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"
)

// rateLimiter enforces a maximum number of events within a sliding time window,
// used to stay under a provider's requests-per-minute cap (e.g. Cerebras' free
// tier: 5 req/min). acquire blocks until recording another event would not
// exceed the limit, logging while it waits so the user sees why processing
// paused. It is safe for concurrent use, though the cleaner drives it
// sequentially.
type rateLimiter struct {
	name   string
	limit  int
	window time.Duration

	mu     sync.Mutex
	events []time.Time

	// now and sleep are injectable so tests can drive a fake clock.
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

// rateLimitWindow is the sliding window used to enforce a per-minute request
// cap. It is deliberately longer than 60s: a provider counts requests in its
// own ~60s window, so padding ours ensures a fresh burst of requests never
// overlaps the tail of the previous burst — the overlap that otherwise produces
// sporadic 429s right at the window boundary. Videos with few chunks still run
// unthrottled, since the window only fills once the request cap is reached.
const rateLimitWindow = 75 * time.Second

// newRateLimiter builds a limiter allowing limit events per window.
func newRateLimiter(name string, limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		name:   name,
		limit:  limit,
		window: window,
		now:    time.Now,
		sleep:  sleepCtx,
	}
}

// acquire blocks until an event may be recorded without exceeding limit events
// per window, then records it. It returns ctx.Err() if the context is canceled
// while waiting.
func (rl *rateLimiter) acquire(ctx context.Context) error {
	for {
		rl.mu.Lock()
		now := rl.now()
		rl.prune(now)
		if len(rl.events) < rl.limit {
			rl.events = append(rl.events, now)
			rl.mu.Unlock()
			return nil
		}
		// The window is full: wait until the oldest event ages out.
		wait := rl.events[0].Add(rl.window).Sub(now)
		rl.mu.Unlock()

		if wait <= 0 {
			continue // a boundary event just expired; re-check immediately.
		}
		fmt.Fprintf(os.Stderr,
			"⏳ %s: достигнут лимит %d запр./мин — жду %s до продолжения…\n",
			rl.name, rl.limit, wait.Round(time.Second))
		if err := rl.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// reset clears the recorded events. It is called after waiting out a confirmed
// server-side 429, since the provider's own window has elapsed — realigning our
// counter avoids a redundant second wait on the immediate retry.
func (rl *rateLimiter) reset() {
	rl.mu.Lock()
	rl.events = nil
	rl.mu.Unlock()
}

// prune drops events that have aged out of the window. Callers hold rl.mu.
func (rl *rateLimiter) prune(now time.Time) {
	cutoff := now.Add(-rl.window)
	i := 0
	for i < len(rl.events) && !rl.events[i].After(cutoff) {
		i++
	}
	rl.events = rl.events[i:]
}

// sleepCtx waits for d, returning early with an error if ctx is canceled.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
