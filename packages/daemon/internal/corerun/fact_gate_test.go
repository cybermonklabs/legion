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
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// observedGatePool is a pool that counts the fact gates taken and released on it, and names the
// project whose barrier its transactions take.
type observedGatePool struct {
	*pgxpool.Pool
	taken     atomic.Int32
	exclusive atomic.Int32
	released  atomic.Int32
}

func (p *observedGatePool) FactGate(_ context.Context, exclusive bool) (func(), error) {
	p.taken.Add(1)
	if exclusive {
		p.exclusive.Add(1)
	}
	return func() { p.released.Add(1) }, nil
}

func (*observedGatePool) Project() string { return testpg.Project }

type gateTally struct {
	tally
	pool     *observedGatePool
	observed atomic.Int32
}

func (c *gateTally) OpenFact(ctx context.Context) context.Context {
	pg.OnCommit(ctx, func() { c.observed.Store(c.pool.released.Load()) })
	return ctx
}

func (*gateTally) SettleFact(context.Context, pgx.Tx) error { return nil }

// An apply outside a fact waits in the pool's fact gate, held exclusive, before it opens its
// transaction, and releases it at commit before later commit hooks run.
func TestAComposedApplyReleasesItsFactGateAtCommit(t *testing.T) {
	t.Parallel()
	pool := &observedGatePool{Pool: tallyPool(t)}
	adapter := &gateTally{pool: pool}
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](pool, adapter).WithClock(clocktest.New(epoch))
	apply(t, runner, "s", "one", tallyEvent{Kind: "add", N: 1})
	if got, exclusive := pool.taken.Load(), pool.exclusive.Load(); got != 1 || exclusive != 1 {
		t.Errorf("fact gates taken = %d, %d of them exclusive; want 1, exclusive", got, exclusive)
	}
	if got := pool.released.Load(); got < 1 {
		t.Errorf("fact gates released = %d, want it released", got)
	}
	if got := adapter.observed.Load(); got != 1 {
		t.Errorf("release observed by the next commit hook = %d, want 1", got)
	}
}
