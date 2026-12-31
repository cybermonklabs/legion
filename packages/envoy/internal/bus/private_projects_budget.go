package bus

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type privateProjectsBudgetKey struct{}

type privateProjectsBudget struct {
	mu    sync.Mutex
	until time.Time
}

// WithPrivateProjectsWriteBudget shares one two-second window across a pass's Sync calls.
// The window starts with its first key write, so database repairs get no second write window.
func WithPrivateProjectsWriteBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, privateProjectsBudgetKey{}, &privateProjectsBudget{})
}

func privateProjectsWrites(ctx context.Context, timers clock.Clock) (context.Context, context.CancelFunc) {
	budget, ok := ctx.Value(privateProjectsBudgetKey{}).(*privateProjectsBudget)
	if !ok {
		return clock.WithShownTimeout(timers, ctx, privateProjectsWriteWait)
	}
	budget.mu.Lock()
	now := timers.Now()
	if budget.until.IsZero() {
		budget.until = now.Add(privateProjectsWriteWait)
	}
	remaining := budget.until.Sub(now)
	budget.mu.Unlock()
	return clock.WithShownTimeout(timers, ctx, remaining)
}

type privateProjectsGate struct {
	once sync.Once
	held chan struct{}
}

func (g *privateProjectsGate) lock(ctx context.Context) error {
	g.once.Do(func() { g.held = make(chan struct{}, 1) })
	select {
	case g.held <- struct{}{}:
		if err := ctx.Err(); err != nil {
			g.unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *privateProjectsGate) unlock() { <-g.held }
