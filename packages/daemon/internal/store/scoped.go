package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type factGated interface {
	FactGate(ctx context.Context, exclusive bool) (release func(), err error)
}

func TransactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	return transactScoped(ctx, pool, what, scope, pgx.ReadWrite, write)
}

// ReadScoped uses the same runner as TransactScoped. A standalone read opens read-only,
// with no epoch lock or transaction ID; a nested read keeps the outer transaction's mode.
func ReadScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, read func(context.Context, pgx.Tx) error) error {
	return transactScoped(ctx, pool, what, scope, pgx.ReadOnly, read)
}

func transactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, mode pgx.TxAccessMode, write func(context.Context, pgx.Tx) error) error {
	if options, joining := pg.CommitOptions(ctx); joining {
		if mode != pgx.ReadOnly {
			options = pgx.TxOptions{}
		}
		return pg.TransactRaw(ctx, pool, options, scopedWrite(what, scope, write, nil))
	}
	ctx = pg.InClass(ctx, pg.ClassFacts)
	for attempt := 1; ; attempt++ {
		err := scopedAttempt(ctx, pool, what, scope, mode, write)
		if err == nil {
			return nil
		}
		if errors.Is(err, pg.ErrCommitOutcomeUnknown) {
			return err
		}
		next, reason, retry := treelock.Next(scope, err, attempt)
		if !retry {
			return err
		}
		treelock.NoteFallback(what, reason)
		scope = next
	}
}

func scopedAttempt(ctx context.Context, pool TxPool, what string, scope treelock.Scope, mode pgx.TxAccessMode, write func(context.Context, pgx.Tx) error) error {
	release := func() {}
	if gate, ok := pool.(factGated); ok {
		var err error
		if release, err = gate.FactGate(ctx, scope.Kind == treelock.KindExclusive); err != nil {
			return fmt.Errorf("%s: wait for the pool's fact gate: %w", what, err)
		}
	}
	defer release()
	return pg.TransactRaw(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: mode}, scopedWrite(what, scope, write, release))
}

func scopedWrite(what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error, release func()) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if release != nil {
			pg.OnCommitReleasing(ctx, release)
			treelock.HeldOf(ctx).MarkRunner()
		}
		if err := treelock.Take(ctx, tx, scope); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return write(ctx, tx)
	}
}
