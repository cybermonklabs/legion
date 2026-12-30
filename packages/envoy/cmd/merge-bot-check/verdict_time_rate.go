package main

import (
	"cmp"
	"context"
	"net/http"
	"strings"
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

func (b *verdictReadBudget) retry(status int, headers http.Header, message string, secondary *time.Duration) bool {
	if b == nil || status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return false
	}
	remaining, after := headers.Get("X-RateLimit-Remaining"), headers.Get("Retry-After")
	message = strings.ToLower(message)
	secondaryWording := strings.Contains(message, "secondary rate limit") || strings.Contains(message, "secondary rate-limit") ||
		strings.Contains(message, "abuse detection mechanism")
	if status != http.StatusTooManyRequests && remaining != "0" && after == "" &&
		!secondaryWording && !strings.Contains(message, "rate limit") {
		return false
	}
	now := cmp.Or(b.clock, clock.Real()).Now()
	delay := githubrate.LimitWait(headers, now)
	if after == "" && (remaining != "0" || secondaryWording) {
		*secondary = min(max(*secondary*2, time.Minute), 15*time.Minute)
		delay = max(delay, *secondary)
	}
	b.observe(headers)
	b.hold(now.Add(max(delay, time.Second)))
	return true
}
