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

type admissionScope struct{}

func InAdmission(ctx context.Context) bool {
	active, _ := ctx.Value(admissionScope{}).(bool)
	return active
}

func LockAdmission(ctx context.Context, tx pgx.Tx) error {
	if InAdmission(ctx) {
		return nil
	}
	// Slot indexes are unique across projects in this database.
	return pg.TakeLock(ctx, tx, pg.KeyEngine, "admission")
}

func TransactAdmission(ctx context.Context, pool TxPool, write func(context.Context, pgx.Tx) error) error {
	return Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := LockAdmission(ctx, tx); err != nil {
			return fmt.Errorf("lock admission capacity: %w", err)
		}
		return write(context.WithValue(ctx, admissionScope{}, true), tx)
	})
}

// TransactKept runs write in one transaction that takes the exclusive tree lock and then the lock of admission before its
// first row. It is for a write of rows that both a fact and a pass of admission write. A fact and a project-wide pass hold
// the first of the two, a pass of admission the second alone, and each can lock these rows, and the claims, of several trees
// in an order that no other write could follow.
func TransactKept(ctx context.Context, pool TxPool, what string, write func(context.Context, pgx.Tx) error) error {
	return TransactScoped(ctx, pool, what, treelock.WithAdmission(), write)
}

// TransactScoped runs write in one transaction under the locks of scope. It runs write again where treelock.Next says so, so
// write sets anew all that it leaves outside the transaction. A write that joins its caller's transaction runs again only with
// that transaction.
func TransactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	return transactScoped(ctx, pool, what, scope, pgx.ReadWrite, write)
}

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
		treelock.NoteFallback(what, reason, err)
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
		if scope.Admission {
			if _, err := tx.Exec(ctx, "select from outbox for update"); err != nil {
				return err
			}
		}
		if err := treelock.Take(ctx, tx, scope); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if scope.Admission {
			if err := LockAdmission(ctx, tx); err != nil {
				return fmt.Errorf("%s: lock admission: %w", what, err)
			}
		}
		return write(ctx, tx)
	}
}
