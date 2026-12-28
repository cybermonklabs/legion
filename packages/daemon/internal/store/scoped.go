package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// admissionAttempts bounds the attempts of an admission transaction that Postgres ended
// as a deadlock victim (40P01).
const admissionAttempts = 5

// TransactAdmission runs write under the admission lock, at read committed. Admission
// locks the issue rows it will write after the admission lock, and the workflow engine
// locks an issue row before it reads it under the barrier. Each side locks its own rows in
// key order, but two sides can still wait on each other's rows; Postgres then ends one
// transaction with 40P01. In its own transaction, TransactAdmission runs again on 40P01,
// at most admissionAttempts times in all. Every write it runs is a database write or a
// hook that runs only after a commit, so an attempt that Postgres ended leaves nothing.
// A TransactAdmission that joins an open transaction does not run again: the outer
// caller owns the retry.
func TransactAdmission(ctx context.Context, pool TxPool, write func(context.Context, pgx.Tx) error) error {
	ctx = pg.InClass(ctx, pg.ClassFacts)
	admission := func(ctx context.Context, tx pgx.Tx) error {
		if err := LockAdmission(ctx, tx); err != nil {
			return fmt.Errorf("lock admission capacity: %w", err)
		}
		return write(context.WithValue(ctx, admissionScope{}, true), tx)
	}
	if _, joining := pg.CommitOptions(ctx); joining {
		return Transact(ctx, pool, admission)
	}
	var err error
	for attempt := 1; attempt <= admissionAttempts; attempt++ {
		if err = Transact(ctx, pool, admission); !IsDeadlock(err) || ctx.Err() != nil {
			return err
		}
	}
	return fmt.Errorf("admission transaction: Postgres ended all %d attempts with SQLSTATE 40P01: %w", admissionAttempts, err)
}

// IsDeadlock reports whether Postgres ended the transaction as a deadlock victim.
func IsDeadlock(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Code == "40P01"
}

// LockIssueRows locks the issue rows of keys, in key order, for the rest of tx.
func LockIssueRows(ctx context.Context, tx pgx.Tx, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `select 1 from issues where key = any($1) order by key for update`, keys); err != nil {
		return fmt.Errorf("lock the issue rows %v: %w", keys, err)
	}
	return nil
}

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
