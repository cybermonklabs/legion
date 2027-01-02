package testpg

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func TransactUnserialized(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
	return transactMarked(ctx, pool, true, write)
}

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
