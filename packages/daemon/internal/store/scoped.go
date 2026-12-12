package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// factGated is a pool with a fact gate (Pool.FactGate). A pool without one, such as a test's pgx
// pool, lets every attempt in at once.
type factGated interface {
	FactGate(ctx context.Context, exclusive bool) (release func(), err error)
}

// TransactScoped is the one runner of a write that takes the project barrier: each attempt takes
// the pool's fact gate (exclusive for an exclusive scope), then runs one transaction that takes
// scope's barrier and keys (treelock.Take) before write. The gate is released as the first commit
// hook, after the hooks registered with pg.OnCommitBeforeRelease, and when the attempt returns, so
// an attempt that does not commit releases it too. An attempt refused for a reason treelock.Next
// names is tried again under the scope Next picks, at most treelock.MaxAttempts times in all, and
// asks for its gate only after the failed attempt released its own; each such retry is counted and
// logged (treelock.NoteFallback, which names the write by what). Every other error returns as the
// attempt answered it, so a caller sees the error its write returned. A write whose commit's
// outcome the store cannot say is not retried. On a context whose transaction is open, write joins
// it under a savepoint and takes the barrier there, with no gate and no retry of its own: the open
// transaction's runner retries it.
func TransactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	if pg.CommitScoped(ctx) {
		return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			if err := treelock.Take(ctx, tx, scope); err != nil {
				return err
			}
			return write(ctx, tx)
		})
	}
	for attempt := 1; ; attempt++ {
		err := scopedAttempt(ctx, pool, scope, write)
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

// scopedAttempt is one attempt of TransactScoped: the gate, then one transaction.
func scopedAttempt(ctx context.Context, pool TxPool, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	release := func() {}
	if gate, ok := pool.(factGated); ok {
		var err error
		if release, err = gate.FactGate(ctx, scope.Kind == treelock.KindExclusive); err != nil {
			return fmt.Errorf("wait for the pool's fact gate: %w", err)
		}
	}
	defer release()
	return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		pg.OnCommitReleasing(ctx, release)
		if err := treelock.Take(ctx, tx, scope); err != nil {
			return err
		}
		return write(ctx, tx)
	})
}
