package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
// is released after the hooks registered with pg.OnCommitFirst and pg.OnCommitBeforeRelease,
// before ordinary hooks. It is also released when the attempt returns without committing. An
// attempt refused for a reason treelock.Next names is tried again under the scope Next picks, at most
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
		return pg.TransactRaw(ctx, pool, options, scopedWrite(what, scope, write, nil, nil))
	}
	ctx = pg.InClass(ctx, pg.ClassFacts)
	// The fact this write applies counts here alone: a write its handlers open is no fact.
	factName, census := treelock.FactOf(ctx)
	ctx = treelock.WithFact(ctx, "", false)
	// began is the scope the fact's first attempt asked for (intake.ScopeOf), which its census line
	// names whatever fact_scope says.
	began := scope.Kind
	if treelock.Serial() {
		// Under fact_scope serial every write runs exclusive from its first attempt, keeping the
		// projects its scope names, so that treelock.Next runs a write the fence refuses for a tree
		// of another project (LGT04) again holding that project's barrier too, as it runs an
		// exclusive write under tree.
		scope = treelock.ExclusiveOf(scope.Projects...)
	}
	var fallbacks []treelock.Fallback
	// start is the reason the write began exclusive where the spec gives one (treelock.SlotOwed).
	var start treelock.Fallback
	for attempt := 1; ; attempt++ {
		taken, err := scopedAttempt(ctx, pool, what, scope, mode, write)
		if err == nil {
			if factName != "" {
				if scope.Kind == treelock.KindExclusive || treelock.Serial() {
					treelock.NoteExclusiveCommit(factName)
				}
				if census {
					writeCensusLine(factName, began, fallbacks, start)
				}
			}
			return nil
		}
		if errors.Is(err, pg.ErrCommitOutcomeUnknown) {
			return err
		}
		if reason, ok := treelock.StartOf(err); ok && attempt == 1 && scope.Kind != treelock.KindExclusive {
			// The first attempt took nothing and wrote nothing: the write begins exclusive for
			// reason (treelock.SlotOwed), which the census line names, and counts no fallback.
			began, start = treelock.KindExclusive, reason
			scope = treelock.ExclusiveOf(scope.Projects...)
			continue
		}
		next, reason, retry := treelock.Next(scope, err, attempt)
		if !retry {
			return err
		}
		if next.Kind == treelock.KindExclusive {
			// An attempt that runs again exclusive keeps the projects whose trees the attempt
			// before it resolved (spec R2), so it excludes the shared facts of those projects too.
			for _, project := range taken {
				if !slices.Contains(next.Projects, project) {
					next.Projects = append(next.Projects, project)
				}
			}
		}
		treelock.NoteFallback(what, reason)
		fallbacks = append(fallbacks, reason)
		scope = next
	}
}

// scopedAttempt takes the gate and runs one transaction. It answers the projects whose barriers
// the attempt's take held, nil where it took none. The minute line reports an exclusive attempt's
// wait from its request for the gate to the end of its exclusive take (treelock.WithExclusiveWait).
// In a single daemon, it waits at the gate.
func scopedAttempt(ctx context.Context, pool TxPool, what string, scope treelock.Scope, mode pgx.TxAccessMode, write func(context.Context, pgx.Tx) error) ([]string, error) {
	if scope.Kind == treelock.KindExclusive || treelock.Serial() {
		var endWait func()
		ctx, endWait = treelock.WithExclusiveWait(ctx)
		defer endWait()
	}
	release := func() {}
	if gate, ok := pool.(factGated); ok {
		var err error
		if release, err = gate.FactGate(ctx, scope.Kind == treelock.KindExclusive); err != nil {
			return nil, fmt.Errorf("%s: wait for the pool's fact gate: %w", what, err)
		}
	}
	defer release()
	var taken []string
	err := pg.TransactRaw(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: mode}, scopedWrite(what, scope, write, release, &taken))
	return taken, err
}

// scopedWrite is the body of a transaction under the runner: the take of scope, then write. In an
// attempt's own transaction, release is registered before ordinary commit hooks and the held
// record is marked the runner's. A join (release nil) takes under the record of the transaction it
// joins. Where taken is not nil, the projects the take holds are written to it, also where the
// take holds its barriers and keys and then fails (its approval's or move's read
// under the keys, ErrConditionFailed), so the exclusive rerun keeps them (spec R2).
func scopedWrite(what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error, release func(), taken *[]string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if release != nil {
			pg.OnCommitReleasing(ctx, release)
			treelock.HeldOf(ctx).MarkRunner()
			treelock.HeldOf(ctx).MarkFenced()
		}
		err := treelock.Take(ctx, tx, scope)
		if taken != nil {
			*taken = treelock.HeldOf(ctx).Projects()
		}
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return write(ctx, tx)
	}
}
