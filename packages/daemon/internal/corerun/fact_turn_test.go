package corerun_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type observedTurnPool struct {
	*pgxpool.Pool
	taken    atomic.Int32
	released atomic.Int32
}

func (p *observedTurnPool) FactTurn(context.Context) (func(), error) {
	p.taken.Add(1)
	return func() { p.released.Add(1) }, nil
}

type turnTally struct {
	tally
	pool     *observedTurnPool
	observed atomic.Int32
}

func (c *turnTally) OpenFact(ctx context.Context) context.Context {
	pg.OnCommit(ctx, func() { c.observed.Store(c.pool.released.Load()) })
	return ctx
}

func (*turnTally) SettleFact(context.Context, pgx.Tx) error { return nil }

func (*turnTally) ComposedStep(_ context.Context, _ pgx.Tx, _ string, s tallyState, e tallyEvent) (tallyState, []tallyEffect, error) {
	next, effects := tallyStep(s, e)
	return next, effects, nil
}

// A standalone composed apply needs a pool fact turn before opening a
// transaction and must release it at commit before later commit hooks run.
func TestAComposedApplyReleasesItsFactTurnAtCommit(t *testing.T) {
	t.Parallel()
	pool := &observedTurnPool{Pool: tallyPool(t)}
	adapter := &turnTally{pool: pool}
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](pool, adapter, adapter).WithClock(clocktest.New(epoch))
	apply(t, runner, "s", "one", tallyEvent{Kind: "add", N: 1})
	if got := pool.taken.Load(); got != 1 {
		t.Errorf("fact turns taken = %d, want 1", got)
	}
	if got := pool.released.Load(); got != 1 {
		t.Errorf("fact turns released = %d, want 1", got)
	}
	if got := adapter.observed.Load(); got != 1 {
		t.Errorf("release observed by the next commit hook = %d, want 1", got)
	}
}
