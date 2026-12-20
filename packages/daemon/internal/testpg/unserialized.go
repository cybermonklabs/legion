package testpg

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// TransactUnserialized is the transaction of a fact a test runs with no fact gate and no barrier
// taken before its body (intake.TestHooks.Transact): read committed, counted in facts, and marked
// the runner's (treelock.Held.MarkRunner), so a take inside it, such as the workflow core's
// (corerun's LockComposition), takes the barrier exclusive where it is asked, after what the test
// puts the fact in series on. On a context whose transaction is open, write joins it and marks
// nothing. It is test-only, as this package is: production opens a transaction the barrier is
// taken in only through store.TransactScoped.
func TransactUnserialized(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
	if pg.CommitScoped(ctx) {
		return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, write)
	}
	return pg.TransactRaw(pg.InClass(ctx, pg.ClassFacts), pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		treelock.HeldOf(ctx).MarkRunner()
		return write(ctx, tx)
	})
}
