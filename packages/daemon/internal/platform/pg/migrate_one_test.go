package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	oneTxFirstVersion  = 29991231235961
	oneTxSecondVersion = 29991231235962
)

func oneTxSet(second string) []migrations.Migration {
	return []migrations.Migration{
		{Version: oneTxFirstVersion, Name: "29991231235961_one_tx_first.up.sql", SQL: "create table one_tx_first (id integer)"},
		{Version: oneTxSecondVersion, Name: "29991231235962_one_tx_second.up.sql", SQL: second},
	}
}

func applyEach(set []migrations.Migration) func(ctx context.Context, tx *MigrationTx) error {
	return func(ctx context.Context, tx *MigrationTx) error {
		for _, migration := range set {
			if err := tx.Apply(ctx, migration); err != nil {
				return fmt.Errorf("apply %s: %w", migration.Name, err)
			}
		}
		return nil
	}
}

// Every file the one transaction applies records its version only with every other: a later file
// that fails leaves the earlier file's SQL and version row unapplied, and the same files with the
// later one sound record both.
func TestOneMigrationTransactionAppliesEveryFileOrNone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	for _, row := range []struct {
		name, second string
		fails        bool
	}{
		{name: "the second file fails", second: "select * from one_tx_no_such_table", fails: true},
		{name: "the second file cannot run in a transaction", second: "create index concurrently one_tx_index on one_tx_first (id)", fails: true},
		{name: "both files run", second: "create table one_tx_second (id integer)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratorPool(t, testdb.Database(t, "legion_pg_one_tx"), "", "read committed")
			base := firstMigrations(t)
			if _, err := pool.Migrate(ctx, base); err != nil {
				t.Fatalf("migrate the base: %v", err)
			}
			set := oneTxSet(row.second)

			err := pool.MigrateInOneTransaction(ctx, applyEach(set))

			want := versionsOf(base)
			if !row.fails {
				want = append(want, versionsOf(set)...)
			}
			if row.fails != (err != nil) {
				t.Fatalf("MigrateInOneTransaction = %v, want an error %t", err, row.fails)
			}
			if got := recordedBy(ctx, t, pool); !slices.Equal(got, want) {
				t.Errorf("schema_version records %v, want %v", got, want)
			}
			if missing := relationMissing(ctx, t, pool, "one_tx_first"); missing != row.fails {
				t.Errorf("one_tx_first missing %t, want %t: the first file applies only with the second", missing, row.fails)
			}
		})
	}
}

// The transaction's first statement takes the migration lock, and it is the only advisory lock
// the transaction holds when fn starts.
func TestOneMigrationTransactionHoldsTheMigrationLockFirst(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratorPool(t, testdb.Database(t, "legion_pg_one_tx_lock"), "", "read committed")
	want := migrationLockAsHeld(ctx, t, pool)
	var held string

	err := pool.MigrateInOneTransaction(ctx, func(ctx context.Context, tx *MigrationTx) error {
		return tx.QueryRow(ctx, advisoryLocksOfThisBackend).Scan(&held)
	})

	if err != nil {
		t.Fatalf("MigrateInOneTransaction: %v", err)
	}
	if held != want {
		t.Errorf("the transaction holds the advisory locks %q when fn starts, want the migration lock alone %q", held, want)
	}
}

const oneTxProbe = "insert into one_tx_probe (id) values (1)"

func oneTxProbeRows(ctx context.Context, t *testing.T, pool *Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRowText(ctx, "select count(*)::int from one_tx_probe").Scan(&rows); err != nil {
		t.Fatalf("count one_tx_probe: %v", err)
	}
	return rows
}

// A COMMIT whose reply is lost answers a *CommitUnknownError whether the server committed or
// not, so the caller reads what landed; a COMMIT the server answered is no such error.
func TestALostMigrationCommitReplyIsACommitUnknownError(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	for _, row := range []struct {
		name      string
		cut       testdb.Cut
		committed bool
	}{
		{name: "the server committed", cut: testdb.CutAfterCommit, committed: true},
		{name: "the server did not commit", cut: testdb.CutBeforeCommit},
		{name: "the reply came back", committed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dsn := testdb.Database(t, "legion_pg_one_tx_commit")
			observer := migratorPool(t, dsn, "", "read committed")
			if _, err := observer.ExecText(ctx, "create table one_tx_probe (id integer primary key)"); err != nil {
				t.Fatalf("create one_tx_probe: %v", err)
			}
			proxied, fault := testdb.CommitFaults(t, dsn)
			pool := migratorPool(t, proxied, "", "read committed")
			var fired <-chan struct{}
			if row.cut != 0 {
				fired = fault.Cut(oneTxProbe, row.cut)
			}

			err := pool.MigrateInOneTransaction(ctx, func(ctx context.Context, tx *MigrationTx) error {
				_, err := tx.Exec(ctx, oneTxProbe)
				return err
			})

			if fired != nil {
				testdb.Met(t, fired)
			}
			var unknown *CommitUnknownError
			if lost := row.cut != 0; errors.As(err, &unknown) != lost || !lost && err != nil {
				t.Fatalf("MigrateInOneTransaction = %v, want a *CommitUnknownError %t", err, lost)
			}
			want := 0
			if row.committed {
				want = 1
			}
			if got := oneTxProbeRows(ctx, t, observer); got != want {
				t.Errorf("one_tx_probe holds %d rows after the commit, want %d", got, want)
			}
		})
	}
}

const oneTxBlocked = "one_tx_blocked"

func blockTable(ctx context.Context, t *testing.T, dsn string) pgx.Tx {
	t.Helper()
	blocker, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect the blocker: %v", err)
	}
	t.Cleanup(func() { _ = blocker.Close(context.Background()) })
	tx, err := blocker.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the blocker's transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, "lock table "+oneTxBlocked+" in access share mode"); err != nil {
		t.Fatalf("hold %s: %v", oneTxBlocked, err)
	}
	return tx
}

func lockBlocked(attempts *atomic.Int32) func(ctx context.Context, tx *MigrationTx) error {
	return func(ctx context.Context, tx *MigrationTx) error {
		attempts.Add(1)
		if _, err := tx.Exec(ctx, "select set_config('lock_timeout', '100ms', true)"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "lock table "+oneTxBlocked+" in access exclusive mode"); err != nil {
			return fmt.Errorf("lock table %s in access exclusive mode: %w", oneTxBlocked, err)
		}
		_, err := tx.Exec(ctx, "insert into "+oneTxBlocked+" (id) values (1)")
		return err
	}
}

// A lock timeout rolls the attempt back and runs it again from the migration lock until the lock
// is free, and then it commits once.
func TestALockTimeoutRunsTheMigrationTransactionAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.PlainDatabase(t, "legion_pg_one_tx_retry")
	pool := migratorPool(t, dsn, "", "read committed")
	if _, err := pool.ExecText(ctx, "create table "+oneTxBlocked+" (id integer)"); err != nil {
		t.Fatalf("create %s: %v", oneTxBlocked, err)
	}
	blocker := blockTable(ctx, t, dsn)
	var attempts atomic.Int32
	done := make(chan error, 1)
	go func() { done <- pool.MigrateInOneTransaction(ctx, lockBlocked(&attempts)) }()

	testwait.Eventually(t, "the transaction to time out on the held table and run again", func() bool { return attempts.Load() >= 3 })
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("release the table: %v", err)
	}

	if err := testwait.Receive(t, "the migration transaction to commit", done); err != nil {
		t.Fatalf("MigrateInOneTransaction after the table was released: %v", err)
	}
	var rows int
	if err := pool.QueryRowText(ctx, "select count(*)::int from "+oneTxBlocked).Scan(&rows); err != nil {
		t.Fatalf("count %s: %v", oneTxBlocked, err)
	}
	if rows != 1 {
		t.Errorf("%s holds %d rows, want the one row of the attempt that committed", oneTxBlocked, rows)
	}
}

// A lock that stays held past the caller's time fails the transaction with ErrMigrationLockBudget,
// naming the lock the last attempt waited for, and writes nothing.
func TestALockHeldPastTheBudgetFailsNamingTheLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.PlainDatabase(t, "legion_pg_one_tx_budget")
	pool := migratorPool(t, dsn, "", "read committed")
	if _, err := pool.ExecText(ctx, "create table "+oneTxBlocked+" (id integer)"); err != nil {
		t.Fatalf("create %s: %v", oneTxBlocked, err)
	}
	blocker := blockTable(ctx, t, dsn)
	defer func() { _ = blocker.Rollback(context.Background()) }()
	var attempts atomic.Int32
	budget, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	err := pool.MigrateInOneTransaction(budget, lockBlocked(&attempts))

	if !errors.Is(err, ErrMigrationLockBudget) {
		t.Fatalf("MigrateInOneTransaction past its budget = %v, want ErrMigrationLockBudget", err)
	}
	var answer *pgconn.PgError
	if !errors.As(err, &answer) || answer.Code != "55P03" || !strings.Contains(err.Error(), oneTxBlocked) {
		t.Errorf("the failure %q names no lock timeout on %s", err, oneTxBlocked)
	}
	if attempts.Load() < 2 {
		t.Errorf("the transaction ran %d times, want it run again after each lock timeout", attempts.Load())
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("release the table: %v", err)
	}
	var rows int
	if err := pool.QueryRowText(ctx, "select count(*)::int from "+oneTxBlocked).Scan(&rows); err != nil {
		t.Fatalf("count %s: %v", oneTxBlocked, err)
	}
	if rows != 0 {
		t.Errorf("%s holds %d rows after the transaction failed, want none", oneTxBlocked, rows)
	}
}

// An error fn marks with *TryAgainError runs the transaction again; any other error of fn ends it
// after one attempt.
func TestOnlyAMarkedErrorOfFnRunsTheMigrationTransactionAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratorPool(t, testdb.Database(t, "legion_pg_one_tx_marked"), "", "read committed")
	held := errors.New("an open write holds the key")
	for _, row := range []struct {
		name     string
		fail     func(error) error
		attempts int32
	}{
		{name: "a marked error", fail: func(err error) error { return &TryAgainError{Err: err} }, attempts: 3},
		{name: "an unmarked error", fail: func(err error) error { return err }, attempts: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var attempts atomic.Int32

			err := pool.MigrateInOneTransaction(ctx, func(ctx context.Context, tx *MigrationTx) error {
				if attempts.Add(1) < 3 {
					return row.fail(held)
				}
				return nil
			})

			if got := attempts.Load(); got != row.attempts {
				t.Errorf("fn ran %d times, want %d", got, row.attempts)
			}
			if wantErr := row.attempts == 1; wantErr != errors.Is(err, held) {
				t.Errorf("MigrateInOneTransaction = %v, want fn's error %t", err, wantErr)
			}
		})
	}
}
