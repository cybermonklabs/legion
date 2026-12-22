package testpg

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// TransactUnserialized is the transaction of a fact a test runs with no fact gate and no barrier
// anywhere in it (intake.TestHooks.Transact): read committed, counted in facts, marked the runner's
// (treelock.Held.MarkRunner) and waived (treelock.Held.WaiveForTests), so every take inside it,
// the workflow core's (corerun's LockComposition) among them, sends nothing, and only the identity
// keys put the fact in series with another. A take after the identity keys would take them in the
// reverse of a normal fact's order, which PostgreSQL ends as a deadlock (main's #11538 for the fact
// lock). On a context whose transaction is open, write joins it and marks nothing. It is test-only,
// as this package is: production opens a transaction the barrier is taken in only through
// store.TransactScoped.
func TransactUnserialized(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
	return transactMarked(ctx, pool, true, write)
}

// TransactNoBarrierYet is the transaction of an apply a test runs with no fact gate, marked the
// runner's and holding no barrier yet: its first take, such as the workflow core's
// (LockComposition), takes the barrier exclusive where it is asked. A test of the order of locks
// inside that take runs in it (workflowcore's TestAComposedApplyWaitingOnTheBarrierHoldsNoRowOfTheCore).
// On a context whose transaction is open, write joins it and marks nothing.
func TransactNoBarrierYet(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
	return transactMarked(ctx, pool, false, write)
}

func transactMarked(ctx context.Context, pool store.TxPool, waive bool, write func(context.Context, pgx.Tx) error) error {
	if pg.CommitScoped(ctx) {
		return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, write)
	}
	return pg.TransactRaw(pg.InClass(ctx, pg.ClassFacts), pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		held := treelock.HeldOf(ctx)
		held.MarkRunner()
		if waive {
			held.WaiveForTests()
		}
		return write(ctx, tx)
	})
}
