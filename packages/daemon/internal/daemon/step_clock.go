package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type stepClockKey struct {
	issue string
	role  claim.Role
}

type stepTiming struct {
	phase          phase.Phase
	ended, started time.Time
}

// stepClock keeps only unfinished measurements; a restart loses them rather than guessing.
type stepClock struct {
	mu       sync.Mutex
	registry *metrics.Registry
	entries  map[stepClockKey]stepTiming
}

func newStepClock(registry *metrics.Registry) *stepClock {
	return &stepClock{registry: registry, entries: make(map[stepClockKey]stepTiming)}
}

type stepClockContextKey struct{}

// withStepClock shares one clock with workflow transactions and supervision.
func withStepClock(ctx context.Context, c *stepClock) context.Context {
	ctx = context.WithValue(ctx, stepClockContextKey{}, c)
	return metrics.WithStepEnded(ctx, func(issue, role, p string, at time.Time) {
		c.ended(issue, claim.Role(role), phase.Phase(p), at)
	})
}

func stepClockFrom(ctx context.Context) *stepClock {
	c, _ := ctx.Value(stepClockContextKey{}).(*stepClock)
	return c
}

func (c *stepClock) ended(issue string, role claim.Role, p phase.Phase, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[stepClockKey{issue, role}] = stepTiming{phase: p, ended: at}
}

func (c *stepClock) sweep(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.entries {
		if now.Sub(entry.ended) >= 6*time.Hour {
			delete(c.entries, key)
		}
	}
}

func (c *stepClock) started(issue string, role claim.Role, at time.Time) {
	c.mu.Lock()
	key := stepClockKey{issue, role}
	entry, ok := c.entries[key]
	if ok && at.Sub(entry.ended) >= 6*time.Hour {
		delete(c.entries, key)
		ok = false
	}
	if !ok || !entry.started.IsZero() || at.Before(entry.ended) {
		c.mu.Unlock()
		return
	}
	entry.started = at
	c.entries[key] = entry
	c.mu.Unlock()
	c.registry.StepNextStart(metrics.Phase(entry.phase), at.Sub(entry.ended))
}

func (c *stepClock) firstTurn(issue string, role claim.Role, at time.Time) {
	c.mu.Lock()
	key := stepClockKey{issue, role}
	entry, ok := c.entries[key]
	if ok && at.Sub(entry.ended) >= 6*time.Hour {
		delete(c.entries, key)
		ok = false
	}
	if !ok || entry.started.IsZero() || at.Before(entry.started) {
		c.mu.Unlock()
		return
	}
	delete(c.entries, key)
	c.mu.Unlock()
	c.registry.StepFirstTurn(metrics.Phase(entry.phase), at.Sub(entry.ended))
}
