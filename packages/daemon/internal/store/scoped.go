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

// TransactScoped is the one runner of a write that takes the project barrier, and the only opener
// of a transaction in which treelock takes it (treelock.ErrNotRunner): each attempt takes the
// pool's fact gate (exclusive for an exclusive scope), then runs one transaction, counted in the
// facts connection class, that takes scope's barrier and keys (treelock.Take) before write. The gate
// is released as the first commit hook, after the hooks registered with pg.OnCommitBeforeRelease,
// and when the attempt returns, so an attempt that does not commit releases it too. An attempt
// refused for a reason treelock.Next names is tried again under the scope Next picks, at most
// treelock.MaxAttempts times in all, and asks for its gate only after the failed attempt released
// its own; each such retry is counted and logged (treelock.NoteFallback, which names the write by
// what). A wait for the gate or a take of the barrier that fails names the write by what; every
// error of write returns as write answered it, so a caller sees the error its write returned. A
// write whose commit's outcome the store cannot say is not retried. On a context whose
// transaction is open, write joins it under a savepoint, in that transaction's connection class,
// and takes the barrier there with no gate and no retry of its own: the open transaction's runner
// retries it.
func TransactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	if pg.CommitScoped(ctx) {
		return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, scopedWrite(what, scope, write, nil))
	}
	ctx = pg.InClass(ctx, pg.ClassFacts)
	// The fact this write applies counts here alone: a write its handlers open is no fact.
	factName, census := treelock.FactOf(ctx)
	ctx = treelock.WithFact(ctx, "", false)
	began := scope.Kind
	var fallbacks []treelock.Fallback
	for attempt := 1; ; attempt++ {
		err := scopedAttempt(ctx, pool, what, scope, write)
		if err == nil {
			if factName != "" {
				if scope.Kind == treelock.KindExclusive || treelock.Serial() {
					treelock.NoteExclusiveCommit(factName)
				}
				if census {
					writeCensusLine(factName, began, fallbacks)
				}
			}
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
		fallbacks = append(fallbacks, reason)
		scope = next
	}
}

// scopedAttempt is one attempt of TransactScoped: the gate, then one transaction. An exclusive
// attempt's wait, which the minute line reports, runs from its request for the gate to the end of
// its exclusive take (treelock.WithExclusiveWait): in a single daemon the gate is where it waits.
func scopedAttempt(ctx context.Context, pool TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	if scope.Kind == treelock.KindExclusive || treelock.Serial() {
		var endWait func()
		ctx, endWait = treelock.WithExclusiveWait(ctx)
		defer endWait()
	}
	release := func() {}
	if gate, ok := pool.(factGated); ok {
		var err error
		if release, err = gate.FactGate(ctx, scope.Kind == treelock.KindExclusive); err != nil {
			return fmt.Errorf("%s: wait for the pool's fact gate: %w", what, err)
		}
	}
	defer release()
	return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, scopedWrite(what, scope, write, release))
}

// scopedWrite is the body of a transaction under the runner: the take of scope, then write. In an
// attempt's own transaction, release is the attempt's gate release, which becomes the first commit
// hook, and the held record is marked the runner's; a join (release nil) takes under the record of
// the transaction it joins.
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
