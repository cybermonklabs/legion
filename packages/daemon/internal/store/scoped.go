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
// write whose commit's outcome the store cannot say is not retried. Each attempt's transaction
// names read committed, the level every take of the barrier requires (treelock.ErrNotReadCommitted),
// whatever the database's default: a write that waits on another transaction's write of its row
// reads that row again once it commits, the claim's message mark of a listener's report among them
// (store.MarkClaimMessageTx), where at repeatable read it fails to serialize instead. On a context
// whose transaction is open, write joins it under a savepoint, in that transaction's connection
// class, and takes the barrier there with no gate and no retry of its own: the open transaction's
// runner retries it.
func TransactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	return transactScoped(ctx, pool, what, scope, "", write)
}

// TransactScopedReadOnly takes the same barrier as TransactScoped. It opens a standalone
// transaction read-only, without an epoch or transaction ID read. When called inside the runner,
// it joins at the enclosing transaction's access mode.
func TransactScopedReadOnly(ctx context.Context, pool TxPool, what string, scope treelock.Scope, read func(context.Context, pgx.Tx) error) error {
	return transactScoped(ctx, pool, what, scope, pgx.ReadOnly, read)
}

func transactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, mode pgx.TxAccessMode, body func(context.Context, pgx.Tx) error) error {
	// The opening batch sends declared statements before scopedWrite takes the barrier.
	if pg.FirstDeclared(ctx) {
		return pg.ErrFirstUnsent
	}
	if joinedMode := pg.JoinedAccessMode(ctx); joinedMode != "" {
		if mode == pgx.ReadOnly {
			mode = joinedMode
		}
		return pg.TransactRaw(ctx, pool, pgx.TxOptions{AccessMode: mode}, scopedWrite(what, scope, body, nil))
	}
	ctx = pg.InClass(ctx, pg.ClassFacts)
	for attempt := 1; ; attempt++ {
		err := scopedAttempt(ctx, pool, what, scope, mode, body)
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
