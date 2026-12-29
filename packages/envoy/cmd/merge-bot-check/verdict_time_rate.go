package main

import (
	"cmp"
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
)

type verdictReadBudget struct {
	clock clock.Clock
	mu    sync.Mutex
	until time.Time
}

func (b *verdictReadBudget) wait(ctx context.Context) error {
	if b == nil {
		return nil
	}
	clk := cmp.Or(b.clock, clock.Real())
	for {
		b.mu.Lock()
		delay := b.until.Sub(clk.Now())
		b.mu.Unlock()
		if delay <= 0 {
			return ctx.Err()
		}
		if err := clk.Sleep(ctx, delay); err != nil {
			return err
		}
	}
}

func (b *verdictReadBudget) hold(until time.Time) {
	b.mu.Lock()
	if until.After(b.until) {
		b.until = until
	}
	b.mu.Unlock()
}

func (b *verdictReadBudget) observe(headers http.Header) {
	if b == nil || headers.Get("X-RateLimit-Remaining") != "0" {
		return
	}
	clk := cmp.Or(b.clock, clock.Real())
	now := clk.Now()
	reset := goalReset(headers, time.Minute, clk)
	b.hold(now.Add(max(reset.Sub(now), 0) + time.Second))
}

// retry holds the verdict reads for a refused answer and says whether to send the read again. The
// hold is the shared hold rule's (githubrate.HoldOf), read from the answer's status, headers and
// body (whole is whether body is all GitHub sent), as every other GitHub client of the module holds.
func (b *verdictReadBudget) retry(status int, headers http.Header, body []byte, whole bool, secondary *time.Duration) bool {
	if b == nil {
		return false
	}
	now := cmp.Or(b.clock, clock.Real()).Now()
	kind, delay := githubrate.HoldOf(status, headers, body, whole, now)
	if kind == githubrate.NoLimit {
		return false
	}
	if kind == githubrate.SecondaryLimit && headers.Get("Retry-After") == "" {
		*secondary = min(max(*secondary*2, time.Minute), 15*time.Minute)
		delay = max(delay, *secondary)
	}
	b.observe(headers)
	b.hold(now.Add(max(delay, time.Second)))
	return true
}
