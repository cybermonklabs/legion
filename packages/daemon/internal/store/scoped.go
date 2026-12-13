package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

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
	for attempt := 1; ; attempt++ {
		var refusal string
		err := scopedAttempt(ctx, pool, what, scope, write, &refusal)
		if err == nil {
			if scope.Kind != treelock.KindExclusive {
				censusLine("DESIGN_SHARED_LOG", what)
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
		censusLine("DESIGN_FALLBACK_LOG", what+"\t"+string(reason)+"\t"+strings.ReplaceAll(err.Error(), "\t", " ")+"\t"+refusal)
		treelock.NoteFallback(what, reason)
		scope = next
	}
}

var censusMu sync.Mutex

// censusLine (DESIGN census probe) appends line to the file the environment variable names.
func censusLine(env, line string) {
	path := os.Getenv(env)
	if path == "" {
		return
	}
	censusMu.Lock()
	defer censusMu.Unlock()
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(strings.ReplaceAll(line, "\n", " ") + "\n")
		_ = f.Close()
	}
}

// scopedAttempt is one attempt of TransactScoped: the gate, then one transaction.
func scopedAttempt(ctx context.Context, pool TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error, refusal *string) error {
	release := func() {}
	if gate, ok := pool.(factGated); ok {
		var err error
		if release, err = gate.FactGate(ctx, scope.Kind == treelock.KindExclusive); err != nil {
			return fmt.Errorf("%s: wait for the pool's fact gate: %w", what, err)
		}
	}
	defer release()
	return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		err := scopedWrite(what, scope, write, release)(ctx, tx)
		*refusal = treelock.HeldOf(ctx).Refusal()
		return err
	})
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
