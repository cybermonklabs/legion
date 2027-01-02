//go:build testhooks

package store

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/ownerrule"
	"github.com/cybermonklabs/legion/dispatch/poolguard"
)

// TestAWritesCommittedCallbackRunsOnceItsRowIsStored catches a callback that runs before the
// commit, or for a write that a before-commit step or its own commit refused.
func TestAWritesCommittedCallbackRunsOnceItsRowIsStored(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, err := database.Pool.Exec(t.Context(), `create table committed_writes (id int unique deferrable initially deferred)`); err != nil {
		t.Fatalf("make the table the writes store in: %v", err)
	}
	const insert = `insert into committed_writes values ($1) returning id`
	inTransaction := func(ctx context.Context, insert string, id int) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := tx.QueryRow(ctx, insert, id).Scan(new(int)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	const insertTwice = `insert into committed_writes values ($1), ($1) returning id`
	for id, row := range []struct {
		name   string
		write  func(context.Context, int) error
		stores bool
	}{
		{name: "a transaction", write: func(ctx context.Context, id int) error { return inTransaction(ctx, insert, id) }, stores: true},
		{name: "a transaction whose before-commit step refuses", write: func(ctx context.Context, id int) error {
			return inTransaction(WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { return errors.New("refused before commit") }), insert, id)
		}},
		{name: "a transaction whose deferred constraint fails its commit", write: func(ctx context.Context, id int) error {
			return inTransaction(ctx, insertTwice, id)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls := 0
			ctx := WithBeforeWrite(t.Context(), func(context.Context) (func(), error) {
				return func() {
					calls++
					var stored int
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from committed_writes where id = $1`, id).Scan(&stored); err != nil || stored != 1 {
						t.Errorf("the callback found %d stored rows, %v, want the write's one", stored, err)
					}
				}, nil
			}, nil)
			err := row.write(ctx, id)
			if (err == nil) != row.stores {
				t.Fatalf("the write answered %v, want stored=%t", err, row.stores)
			}
			want := 0
			if row.stores {
				want = 1
			}
			if calls != want {
				t.Errorf("the callback ran %d times, want %d", calls, want)
			}
		})
	}
}

// TestARequestPoolsWriteIsCheckedBeforeItTakesAConnection catches a way into a request pool, or to its
// system pool, that stores without the check, or that loses the callback of a write it let through.
func TestARequestPoolsWriteIsCheckedBeforeItTakesAConnection(t *testing.T) {
	t.Parallel()
	system, request := openRequestProbe(t)
	viewer := Viewer{Sees: []string{"PUB"}}
	asViewer := WithOwnerRules(WithViewer(t.Context(), viewer), "POST /probe", []ownerrule.Rule{probeRule})
	insert := func(ctx context.Context, tx pgx.Tx, id int, project string) error {
		_, err := tx.Exec(ctx, `insert into rls_probe values ($1, $2)`, id, project)
		return err
	}
	inTransaction := func(options pgx.TxOptions, store func(context.Context, pgx.Tx, int) error) func(context.Context, int) error {
		return func(ctx context.Context, id int) error {
			tx, err := request.BeginTx(ctx, options)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := store(ctx, tx, id); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	visible := func(ctx context.Context, tx pgx.Tx, id int) error { return insert(ctx, tx, id, "PUB") }
	for index, row := range []struct {
		name  string
		ctx   context.Context
		write func(context.Context, int) error
	}{
		{"a viewer's transaction", asViewer, inTransaction(pgx.TxOptions{}, visible)},
		{"a transaction that stores as the owner", asViewer, inTransaction(pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx, id int) error {
			return AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { return insert(ctx, tx, id, "PRIV") })
		})},
		{"a transaction that finds its viewer in its own snapshot", WithTransactionViewerSource(asViewer,
			func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
				prepared, err := Prepare(viewer)
				return ctx, prepared, err
			}), inTransaction(pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, visible)},
		{"system work given to the request pool", WithSystemWork(t.Context()), inTransaction(pgx.TxOptions{}, visible)},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := 100 + index
			stored := func() (rows int) {
				t.Helper()
				if err := system.Pool.QueryRow(t.Context(), `select count(*) from rls_probe where id = $1`, id).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			refused := errors.New("the credential ended")
			if err := row.write(WithBeforeWrite(row.ctx, func(context.Context) (func(), error) {
				if held := request.Stat().AcquiredConns() + system.Pool.Stat().AcquiredConns(); held != 0 {
					t.Errorf("the check ran after %d connections were taken, want none", held)
				}
				return nil, refused
			}, nil), id); !errors.Is(err, refused) {
				t.Errorf("the refused write answered %v, want the check's refusal", err)
			}
			if rows := stored(); rows != 0 {
				t.Fatalf("the refused write stored %d rows, want none", rows)
			}
			checks, commits := 0, 0
			if err := row.write(WithBeforeWrite(row.ctx, func(context.Context) (func(), error) {
				checks++
				return func() {
					commits++
					if rows := stored(); rows != 1 {
						t.Errorf("the callback found %d stored rows, want the write's one", rows)
					}
				}, nil
			}, nil), id); err != nil {
				t.Fatal(err)
			}
			if checks != 1 || commits != 1 {
				t.Errorf("the admitted write was checked %d times and confirmed %d times, want once each", checks, commits)
			}
		})
	}
}

// TestAWriteIsCheckedOnceBeforeItWaitsForItsTurn catches a check that runs when the write's turn has
// come: one that gets no answer would then hold up each later write of the same owner.
func TestAWriteIsCheckedOnceBeforeItWaitsForItsTurn(t *testing.T) {
	t.Parallel()
	database, issue := openTestStore(t), turnIssues(1)[0]
	if _, err := database.Pool.Exec(turnBackground(t), `create table checked_writes (id int)`); err != nil {
		t.Fatalf("make the table of the checked write: %v", err)
	}
	process := newTurnProcess(t, database, "write-checked", defaultTurnLimits)
	release := holdOutside(t, database, issue)
	first := process.start(turnBackground(t), "the write at the lock", lockEach(issue))
	process.awaitCounts("the first write at the lock", turnCounts{inLine: 1})

	var checks, asked, commits atomic.Int64
	refused := errors.New("the credential ended")
	checked := func(answer error) context.Context {
		return WithBeforeWrite(turnRequestContext(t), func(context.Context) (func(), error) {
			checks.Add(1)
			return func() { commits.Add(1) }, answer
		}, func(context.Context, pgx.Tx) error { asked.Add(1); return nil })
	}
	if _, err := process.pool.BeginInTurn(checked(refused), lockEach(issue)); !errors.Is(err, refused) {
		t.Fatalf("a write that its check refuses got %v while its issue is busy, want the refusal at once", err)
	}
	checks.Store(0)
	write := process.start(checked(nil), "the checked write", func(ctx context.Context, tx pgx.Tx) error {
		if err := LockOwner(ctx, tx, issue); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into checked_writes values (1)`)
		return err
	})
	process.awaitCounts("the checked write behind it", turnCounts{inLine: 1, inMemory: 1})
	release()
	for _, each := range []struct {
		result <-chan turnWriteResult
		what   string
	}{{first, "the first write"}, {write, "the checked write"}} {
		if err := process.granted(each.result, each.what).Commit(turnBackground(t)); err != nil {
			t.Fatalf("commit %s: %v", each.what, err)
		}
	}
	if checks.Load() != 1 || asked.Load() != 1 || commits.Load() != 1 {
		t.Errorf("the write was checked %d times, asked again before its commit %d times and confirmed %d times, want once each", checks.Load(), asked.Load(), commits.Load())
	}
	process.requireNobodyLeft()
}

// TestBeforeWriteRunsBeforeAcquisitionAndSkipsReadOnlyWork catches a check moved
// behind BEGIN, into a read-only transaction, or onto independent bookkeeping.
func TestBeforeWriteRunsBeforeAcquisitionAndSkipsReadOnlyWork(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	refused := errors.New("refused before acquiring a connection")
	var checks atomic.Int64
	ctx := WithBeforeWrite(poolguard.WithTransactionTracking(t.Context()), func(ctx context.Context) (func(), error) {
		if got := checks.Add(1); got > 3 {
			t.Errorf("independent work re-entered the check at call %d", got)
			return nil, refused
		}
		if poolguard.HoldsPooledConnection(ctx) {
			t.Error("the check ran with a pooled connection held")
		}
		if acquired := database.Pool.Stat().AcquiredConns(); acquired != 0 {
			t.Errorf("the check ran after %d connections were acquired, want none", acquired)
		}
		var one int
		if err := database.Pool.QueryRow(ctx, `select 1`).Scan(&one); err != nil || one != 1 {
			t.Errorf("the check could not use the pool before acquisition: %d, %v", one, err)
		}
		independent := AsideFromRequest(ctx)
		tx, err := database.Pool.Begin(independent)
		if err != nil {
			t.Fatalf("the check could not resolve through independent work: %v", err)
		}
		_ = tx.Rollback(independent)
		return nil, refused
	}, nil)
	for _, begin := range []func() (pgx.Tx, error){
		func() (pgx.Tx, error) { return database.Pool.Begin(ctx) },
		func() (pgx.Tx, error) { return database.Pool.BeginTx(ctx, pgx.TxOptions{}) },
		func() (pgx.Tx, error) { return database.Pool.BeginTx(WithAcquireBound(ctx, ctx), pgx.TxOptions{}) },
	} {
		if tx, err := begin(); !errors.Is(err, refused) {
			if tx != nil {
				_ = tx.Rollback(ctx)
			}
			t.Errorf("write transaction answered %v, want the check's refusal", err)
		}
	}
	if got := checks.Load(); got != 3 {
		t.Fatalf("the three write entries made %d checks, want three", got)
	}
	for _, options := range []pgx.TxOptions{{AccessMode: pgx.ReadOnly}, {IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}} {
		tx, err := database.Pool.BeginTx(ctx, options)
		if err != nil {
			t.Fatalf("open a read-only transaction: %v", err)
		}
		if err := tx.QueryRow(ctx, `select 1`).Scan(new(int)); err != nil {
			t.Errorf("read the snapshot: %v", err)
		}
		if nested, err := database.Pool.Begin(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
			if nested != nil {
				_ = nested.Rollback(ctx)
			}
			t.Errorf("nested transaction answered %v, want the existing pool guard", err)
		}
		_ = tx.Rollback(ctx)
	}
	for _, independent := range []context.Context{t.Context(), AsideFromRequest(ctx)} {
		tx, err := database.Pool.Begin(independent)
		if err != nil {
			t.Fatalf("open independent work: %v", err)
		}
		_ = tx.Rollback(independent)
	}
	if got := checks.Load(); got != 3 {
		t.Errorf("read-only, nested or independent work made %d additional checks, want none", got-3)
	}
}
