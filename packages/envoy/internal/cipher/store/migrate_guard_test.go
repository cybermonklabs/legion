package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A broker migration whose lock another transaction holds gives up once the lock timeout runs
// out, naming itself, the lock and its holder, rather than waiting for as long as the holder lives
// with every broker request on that table queued behind it. The Store migrates under a 2 s
// lock_timeout of its Locking, on the real clock, so the lock watch, which dials its own
// connection first, reads every 80 ms (a 25th of the Timeout) and names the lock before Postgres
// gives up, also when the whole tree loads the pod (at 200 ms it missed, in one such run, every
// reading); the error's Timeout says the bound was the Store's.
func TestMigrateBoundsTheWaitForALockAnotherTransactionHolds(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	s.locking = pgmigrate.Locking{Timeout: 2 * time.Second}
	if _, err := s.Pool.Exec(ctx, "create table guard_held (id integer)"); err != nil {
		t.Fatalf("create the held table: %v", err)
	}
	holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	defer held.Rollback(ctx)
	if _, err := held.Exec(ctx, "lock table guard_held in access share mode"); err != nil {
		t.Fatalf("hold the table: %v", err)
	}
	set := fstest.MapFS{
		"migrations/0001_widen_held.up.sql": {Data: []byte("alter table guard_held add column wider integer")},
	}

	bounded := testwait.Context(t)
	err = s.migrate(bounded, set)
	if bounded.Err() != nil {
		t.Fatalf("migrate waited for the held lock until the shared wait's own bound cancelled it (%v): nothing bounds a migration's lock wait", err)
	}
	if err == nil {
		t.Fatal("migrate applied a migration whose lock another transaction held")
	}
	// Postgres's own lock_timeout cancelled it, the one Exec sets to the Store's Locking's Timeout
	// before every migration: a wait that ended any other way — the holder letting go, a
	// statement timeout, this test's context — is not the bound this row is about.
	var lockTimeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &lockTimeout) {
		t.Fatalf("migrate gave up with %v; want a *pgmigrate.LockTimeoutError, Postgres cancelling it at the %s lock_timeout Exec sets", err, s.locking.Timeout)
	}
	if lockTimeout.Timeout != s.locking.Timeout {
		t.Errorf("migrate gave up under a lock_timeout of %s; want %s, the Timeout of the Store's Locking", lockTimeout.Timeout, s.locking.Timeout)
	}
	holderPID := strconv.FormatUint(uint64(holder.PgConn().PID()), 10)
	for _, want := range []string{"0001_widen_held.up.sql", "AccessExclusiveLock", "guard_held", "pid " + holderPID, "diagnosis of pid " + holderPID, "pg_stat_activity"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("migrate error = %q, want it to name %q", err, want)
		}
	}
	if left := existingTables(t, s, "broker_schema_migrations"); len(left) != 0 {
		t.Errorf("the migration that gave up committed %v; want its whole transaction rolled back", left)
	}
}

// The runner pins each of its transactions (Locking.Pin) right after its advisory lock, so the
// statements it runs on broker_schema_migrations before the first migration's own pin are bounded
// by the Store's lock_timeout too. Here another connection holds ACCESS EXCLUSIVE on an existing
// broker_schema_migrations in an open transaction. On PostgreSQL 18.6, create table if not exists
// takes no lock on a table that exists, and neither does the read of its columns from
// information_schema, so the statement that waits is the first that touches the table:
//
//   - on a table an earlier runner created, the ALTER TABLE that adds the identity columns, in the
//     runner's first transaction, under ACCESS EXCLUSIVE. That transaction is tried again on a
//     timeout (Locking.RetryVersionTableLockTimeouts), so a holder that stays fails the boot
//     once the Locking's RetryBudget has run out, here after three waits, and one
//     that ends after the first, as a pg_dump does, lets the boot go on and apply its migration;
//   - on a table this runner created, the read of every recorded row, in its second transaction,
//     under ACCESS SHARE, which is not tried again: that transaction applies every migration.
//
// A boot that gives up fails with a lock-timeout error (SQLSTATE 55P03) rather than wait for as
// long as the holder lives, and the error does not read as a refusal of the recorded rows.
func TestMigrateBoundsTheWaitOfItsFirstVersionTableStatement(t *testing.T) {
	const threeAttempts = 6 * time.Second
	earlier := "create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now())"
	for name, tc := range map[string]struct {
		table string
		// timeout is the Timeout of the row's Locking, the lock_timeout the runner sets.
		timeout  time.Duration
		attempts int
		release  bool
	}{
		"an earlier runner's table": {table: earlier, timeout: 100 * time.Millisecond, attempts: 3},
		// The row reads when its statement began waiting from pg_stat_activity, polled at
		// testwait's pace of 10 ms, and that read must land inside the wait, since no row names the
		// holder once Postgres has cancelled the statement: 500 ms gives the poll about fifty
		// readings, where 100 ms would give about ten.
		"this runner's table":                        {table: "create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), " + pgmigrate.IdentityColumns + ")", timeout: 500 * time.Millisecond},
		"a holder that ends after the first attempt": {table: earlier, timeout: 100 * time.Millisecond, release: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := emptySchemaStore(t)
			fake := clocktest.New(time.Unix(0, 0).UTC())
			s.locking = pgmigrate.Locking{Timeout: tc.timeout, RetryBudget: threeAttempts, Clock: fake}
			if _, err := s.Pool.Exec(ctx, tc.table); err != nil {
				t.Fatalf("create the version table: %v", err)
			}
			holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatalf("connect the holder: %v", err)
			}
			t.Cleanup(func() { holder.Close(context.Background()) })
			held, err := holder.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder's transaction: %v", err)
			}
			if _, err := held.Exec(ctx, "lock table broker_schema_migrations in access exclusive mode"); err != nil {
				t.Fatalf("hold the version table: %v", err)
			}
			defer held.Rollback(ctx)
			set := fstest.MapFS{
				"migrations/0001_guard_first.up.sql": {Data: []byte("create table guard_first (id integer)")},
			}
			pauseAfter := func(n int, done <-chan error) time.Time {
				pause := fake.Now().Add(pgmigrate.LockTimeoutRetryPause << (n - 1))
				testwait.UntilBeforeAnswer(t, "the runner's pause after attempt "+strconv.Itoa(n), "migrate", done, func() ([]time.Time, bool) {
					armed := fake.Armed()
					return armed, slices.ContainsFunc(armed, pause.Equal)
				})
				return pause
			}

			beginPauses := fake.Arms()
			bounded := testwait.Context(t)
			migrated := make(chan error, 1)
			go func() { migrated <- s.migrate(bounded, set) }()
			if tc.release {
				pause := pauseAfter(1, migrated)
				if err := held.Rollback(ctx); err != nil {
					t.Fatalf("end the holder's transaction after the first attempt: %v", err)
				}
				fake.Set(pause)
			}
			// A holder that stays makes every attempt but the last end in a pause.
			for n := 1; n < tc.attempts; n++ {
				fake.Set(pauseAfter(n, migrated))
			}
			var began time.Time
			if !tc.release && tc.attempts == 0 {
				holderPID := int32(holder.PgConn().PID())
				began = testwait.Until(t, "the runner's statement to wait on the held version table", func() (time.Time, bool) {
					var started *time.Time
					if err := s.Pool.QueryRow(ctx, `select max(query_start) from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, holderPID).Scan(&started); err != nil {
						t.Fatalf("read the runner's wait behind pid %d: %v", holderPID, err)
					}
					if started == nil {
						return time.Time{}, false
					}
					return *started, true
				})
			}
			err = testwait.Receive(t, "migrate to return", migrated)
			if bounded.Err() != nil {
				t.Fatalf("migrate waited for the held version table until the shared wait's own bound cancelled it (%v): nothing bounds the runner's first statement on the version table", err)
			}
			if tc.release {
				if err != nil {
					t.Fatalf("migrate returned %v; want the attempt after the holder ended to go through", err)
				}
				if left := existingTables(t, s, "guard_first"); len(left) != 1 {
					t.Errorf("the boot that went on did not apply its migration: tables %v", left)
				}
				return
			}
			// Postgres's own lock_timeout cancelled it, the one Pin sets to the Store's Locking's
			// Timeout right after the runner's advisory lock (lockAndPin): a wait that ended any
			// other way — the holder letting go, a statement timeout, this test's context — is not
			// the bound this row is about.
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
				t.Fatalf("migrate returned %v; want a lock-timeout error (SQLSTATE 55P03), Postgres cancelling it at the %s lock_timeout Pin sets", err, s.locking.Timeout)
			}
			if got, want := fake.Arms()-beginPauses, max(0, tc.attempts-1); got != want {
				t.Errorf("migrate armed %d retry pauses, want %d", got, want)
			}
			if tc.attempts == 0 {
				// On the database's clock, the wait lasted at least the Store's Timeout. It is a
				// lower bound, which no load on the runner or the database can fail, and a runner
				// that waits under a shorter lock_timeout than its Locking's fails it.
				var ended time.Time
				if err := s.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&ended); err != nil {
					t.Fatalf("read the database's clock: %v", err)
				}
				if waited := ended.Sub(began); waited < s.locking.Timeout {
					t.Errorf("on the database's clock, migrate gave up %s after its statement began waiting, before %s: it ran under a shorter lock_timeout", waited, s.locking.Timeout)
				}
			}
			if pgmigrate.IsRefusal(err) {
				t.Errorf("migrate = %v; a lock timeout reads as a refusal of the recorded rows, whose remedy is a reset", err)
			}
			if left := existingTables(t, s, "guard_first"); len(left) != 0 {
				t.Errorf("the run that gave up committed %v; want its whole transaction rolled back", left)
			}
		})
	}
}

// A broker run's step on broker_schema_migrations spends the run's retry budget only in its
// attempts that time out and the pauses between them, a pause that wakes past the end of the
// budget ends that step with its last error, so migrate begins no migration transaction, and the
// migration transaction, which no retry begins, is cut at what is left of the budget when it
// begins (pgmigrate.Locking.BeforeStep).
// Controls: let the retry start one more attempt after a pause that woke past the end of the
// budget, and the first row fails: the third attempt, the holder gone, adds the identity columns
// and commits, and the migration transaction then runs, so migrate returns nil and the set's
// table exists. Remove the BeforeStep call from migrate, and the third row fails: the transaction
// then runs under the cut of the version-table step's attempt, ten minutes behind, and the
// watch's reading cancels the ALTER's wait, so migrate returns the *pgmigrate.LockTimeoutError of
// that cut.
func TestMigrateBeginsNoMigrationTransactionAfterAPausePastTheRunsBudget(t *testing.T) {
	const budget = 6 * time.Second
	set := fstest.MapFS{"migrations/0001_past_budget.up.sql": {Data: []byte("create table past_budget (id integer)")}}
	t.Run("a version-table step whose pause wakes past the end of the budget", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := emptySchemaStore(t)
		fake := clocktest.New(time.Unix(0, 0).UTC())
		var late atomic.Int64
		runner := clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(time.Duration(late.Load())) })
		s.locking = pgmigrate.Locking{Timeout: 100 * time.Millisecond, RetryBudget: budget, Clock: runner}
		if _, err := s.Pool.Exec(ctx, "create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now())"); err != nil {
			t.Fatalf("create an earlier runner's version table: %v", err)
		}
		holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect the holder: %v", err)
		}
		t.Cleanup(func() { holder.Close(context.Background()) })
		held, err := holder.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer held.Rollback(ctx)
		if _, err := held.Exec(ctx, "lock table broker_schema_migrations in access exclusive mode"); err != nil {
			t.Fatalf("hold the version table: %v", err)
		}
		done := make(chan error, 1)
		go func() { done <- s.migrate(ctx, set) }()
		start := fake.Now()
		fake.AwaitArmedAt(t, "the runner's pause of 2s after its first attempt", start.Add(2*time.Second))
		fake.Set(start.Add(2 * time.Second))
		fake.AwaitArmedAt(t, "the runner's pause of 4s after its second attempt", start.Add(6*time.Second))
		if err := held.Rollback(ctx); err != nil {
			t.Fatalf("end the holder's transaction: %v", err)
		}
		late.Store(int64(time.Second))
		fake.Set(start.Add(6 * time.Second))
		err = testwait.Receive(t, "migrate to return once the pause after its second attempt woke past the budget", done)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Errorf("migrate after waking past the retry budget = %v, want its last lock timeout (SQLSTATE 55P03)", err)
		}
		columns, err := pgmigrate.VersionTableColumns(ctx, s.Pool, versionTable)
		if err != nil {
			t.Fatalf("read broker_schema_migrations' columns: %v", err)
		}
		if columns["checksum"] != "" {
			t.Error("broker_schema_migrations has the identity columns, want none: the step made a third attempt after its pause woke past the budget")
		}
		if left := existingTables(t, s, "past_budget"); len(left) != 0 {
			t.Errorf("migrate left %v, want no table of the set: it began a migration transaction after the run's budget was spent", left)
		}
		var recorded int
		if err := s.Pool.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&recorded); err != nil {
			t.Fatalf("count the recorded migrations: %v", err)
		}
		if recorded != 0 {
			t.Errorf("broker_schema_migrations records %d migrations, want none", recorded)
		}
	})
	t.Run("a version-table step that succeeds after a long wait with no timed-out attempt", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := emptySchemaStore(t)
		fake := clocktest.New(time.Unix(0, 0).UTC())
		s.locking = pgmigrate.Locking{RetryBudget: budget, Clock: fake}
		held := holdMigrationLock(t, s.Pool.Config().ConnConfig)
		defer held.Rollback(ctx)
		done := make(chan error, 1)
		go func() { done <- s.migrate(ctx, set) }()
		awaitMigrationWait(t, ctx, held, done)
		fake.Advance(10 * time.Minute)
		if err := held.Rollback(ctx); err != nil {
			t.Fatalf("end the holder's transaction: %v", err)
		}
		if err := testwait.Receive(t, "migrate to return once the holder ended", done); err != nil {
			t.Fatalf("migrate returned %v, want nil: the version-table step's one attempt succeeded, which spends none of the run's budget", err)
		}
		if left := existingTables(t, s, "broker_schema_migrations", "past_budget"); len(left) != 2 {
			t.Errorf("migrate left %v, want both tables: the run's budget was not spent", left)
		}
	})
	t.Run("a migration transaction begun after a long successful version-table step, whose wait behind a reader ends within the budget", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := emptySchemaStore(t)
		fake := clocktest.New(time.Unix(0, 0).UTC())
		s.locking = pgmigrate.Locking{Timeout: 5 * time.Second, RetryBudget: budget, Clock: fake}
		if _, err := s.Pool.Exec(ctx, "create table pre (id integer)"); err != nil {
			t.Fatalf("create the table the migration alters: %v", err)
		}
		readerConn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect the reader: %v", err)
		}
		t.Cleanup(func() { readerConn.Close(context.Background()) })
		reader, err := readerConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the reader's transaction: %v", err)
		}
		defer reader.Rollback(ctx)
		if _, err := reader.Exec(ctx, "select count(*) from pre"); err != nil {
			t.Fatalf("read pre: %v", err)
		}
		held := holdMigrationLock(t, s.Pool.Config().ConnConfig)
		defer held.Rollback(ctx)
		alter := fstest.MapFS{"migrations/0001_pre_c.up.sql": {Data: []byte("alter table pre add column c integer")}}
		done := make(chan error, 1)
		go func() { done <- s.migrate(ctx, alter) }()
		awaitMigrationWait(t, ctx, held, done)
		fake.Advance(10 * time.Minute)
		if err := held.Rollback(ctx); err != nil {
			t.Fatalf("end the migration lock's holder: %v", err)
		}
		awaitMigrationWait(t, ctx, reader, done)
		cut := fake.Now().Add(budget)
		tick := testwait.UntilBeforeAnswer(t, "the lock watch to arm its first read and the new budget cut", "migrate", done, func() (time.Time, bool) {
			armed := fake.Armed()
			if len(armed) != 2 || !armed[1].Equal(cut) {
				return time.Time{}, false
			}
			return armed[0], true
		})
		fake.Set(tick)
		testwait.UntilBeforeAnswer(t, "the lock watch to rearm after reading the blocked ALTER", "migrate", done, func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, len(armed) == 2 && armed[0].After(tick) && armed[0].Before(cut) && armed[1].Equal(cut)
		})
		if err := reader.Rollback(ctx); err != nil {
			t.Fatalf("end the reader's transaction: %v", err)
		}
		if err := testwait.Receive(t, "migrate to return once the reader ended", done); err != nil {
			t.Fatalf("migrate returned %v, want nil: the migration transaction's cut is 6 s after it began, and the ALTER's wait ended within it", err)
		}
		columns, err := pgmigrate.VersionTableColumns(ctx, s.Pool, "pre")
		if err != nil {
			t.Fatalf("read pre's columns: %v", err)
		}
		if columns["c"] == "" {
			t.Errorf("pre has the columns %v, want c: the migration applied", columns)
		}
	})
}

func awaitMigrationWait(t *testing.T, ctx context.Context, holder pgx.Tx, done <-chan error) {
	t.Helper()
	pid := holder.Conn().PgConn().PID()
	testwait.UntilBeforeAnswer(t, "a migration backend to wait behind the held lock", "migrate", done, func() (bool, bool) {
		var waiting bool
		if err := holder.QueryRow(ctx, "select exists (select from pg_locks where not granted and $1 = any(pg_blocking_pids(pid)))", int32(pid)).Scan(&waiting); err != nil {
			t.Fatalf("read the backends waiting behind %d: %v", pid, err)
		}
		return waiting, waiting
	})
}

func holdMigrationLock(t *testing.T, config *pgx.ConnConfig) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	held, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	if _, err := held.Exec(ctx, `select pg_advisory_xact_lock($1)`, int64(8330001)); err != nil {
		_ = held.Rollback(ctx)
		t.Fatalf("take the broker's migration lock: %v", err)
	}
	return held
}

// On a broker_schema_migrations an earlier runner created, the ALTER TABLE that adds the identity
// columns takes ACCESS EXCLUSIVE on the table, and every read of the table queues behind that
// lock, a request's of an earlier release among them (its rollout bridge for migration 0013 read
// the table on each ask beside a live grant). The runner commits the ALTER in a short
// transaction of its own, so the lock is gone before any pending migration runs: here the
// pending migration records, while it runs, how many ACCESS EXCLUSIVE locks on the table are
// granted, and finds none. The control is a table this runner created, which needs no ALTER and
// reads none either; with the ALTER back in the run's one transaction, the first row reads 1.
func TestMigrateReleasesTheVersionTablesAlterLockBeforeItsMigrations(t *testing.T) {
	for name, table := range map[string]string{
		"an earlier runner's table":    "create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now())",
		"control: this runner's table": "create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), " + pgmigrate.IdentityColumns + ")",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := emptySchemaStore(t)
			if _, err := s.Pool.Exec(ctx, table); err != nil {
				t.Fatalf("create the version table: %v", err)
			}
			set := fstest.MapFS{"migrations/0001_lock_probe.up.sql": {Data: []byte(
				"create table lock_probe as select count(*) as held from pg_locks where relation = 'broker_schema_migrations'::regclass and mode = 'AccessExclusiveLock' and granted")}}
			if err := s.migrate(ctx, set); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			var held int
			if err := s.Pool.QueryRow(ctx, "select held from lock_probe").Scan(&held); err != nil {
				t.Fatalf("read the probe: %v", err)
			}
			if held != 0 {
				t.Errorf("while the pending migration ran, %d ACCESS EXCLUSIVE locks on broker_schema_migrations were granted; want 0: the ALTER's lock is held through the migrations", held)
			}
		})
	}
}

// A migration whose own text runs a session SET, one without LOCAL, leaves that setting on its
// connection past the commit. The runner resets that connection's session before it goes back to
// the pool (releaseMigrationConn, pgmigrate.ResetSession), so after migrate returns no connection
// the pool can give carries the migration's statement_timeout or search_path. The test holds as
// many connections as the pool can give at once (its MaxConns) and reads each, because the
// migration ran on one of them. The pool is capped at 4, which is what pgxpool's default
// (max(4, NumCPU)) gives on CI's 4-CPU runner: left at that default on a many-CPU machine, the
// pool asks for more connections than a Postgres at its default max_connections (100) has, as it
// did for 288 on a 288-CPU box. The store's search_path is a connection option (emptySchemaStore),
// so the reset gives back the test's schema, which a new connection reads too. The control runs
// the same SETs in a committed transaction on a connection of its own and reads them back: the SETs
// survive a commit, so the row shows that the reset clears them.
//
// Control: remove the pgmigrate.ResetSession call from releaseMigrationConn, so the connection
// goes back as it is, and this fails: a pooled connection reads 77s and the row's schema.
func TestMigrateResetsTheSessionSettingsAMigrationLeftOnItsConnection(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t, "pool_max_conns=4")
	schema := "broker_migrate_leak"
	leaked := schema + ", public"
	set := fstest.MapFS{
		"migrations/0001_schema.up.sql": {Data: []byte("create schema " + schema)},
		"migrations/0002_leak.up.sql":   {Data: []byte("set statement_timeout = '77s'; set search_path = " + leaked)},
	}
	if err := s.migrate(ctx, set); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const read = "select current_setting('statement_timeout'), current_setting('search_path')"

	// A new connection reads the values that the reset gives, which every pooled connection must
	// read after migrate.
	fresh, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a new connection: %v", err)
	}
	t.Cleanup(func() { fresh.Close(context.Background()) })
	var wantTimeout, wantSearchPath string
	if err := fresh.QueryRow(ctx, read).Scan(&wantTimeout, &wantSearchPath); err != nil {
		t.Fatalf("read a new connection's settings: %v", err)
	}
	if wantTimeout == "77s" || wantSearchPath == leaked {
		t.Fatalf("a new connection already reads the migration's settings (%q, %q), so the row proves nothing", wantTimeout, wantSearchPath)
	}

	acquire := testwait.Context(t)
	held := make([]*pgxpool.Conn, 0, s.Pool.Config().MaxConns)
	t.Cleanup(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	for i := range s.Pool.Config().MaxConns {
		conn, err := s.Pool.Acquire(acquire)
		if err != nil {
			t.Fatalf("acquire pooled connection %d of %d: %v", i+1, s.Pool.Config().MaxConns, err)
		}
		held = append(held, conn)
	}
	for i, conn := range held {
		var timeout, searchPath string
		if err := conn.QueryRow(ctx, read).Scan(&timeout, &searchPath); err != nil {
			t.Fatalf("read pooled connection %d's settings: %v", i+1, err)
		}
		if timeout != wantTimeout || searchPath != wantSearchPath {
			t.Errorf("pooled connection %d reads statement_timeout %q and search_path %q; want %q and %q, the values the reset gives: the migration's session SET reached the pool", i+1, timeout, searchPath, wantTimeout, wantSearchPath)
		}
	}

	control, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("control: connect: %v", err)
	}
	t.Cleanup(func() { control.Close(context.Background()) })
	if _, err := control.Exec(ctx, "begin; set statement_timeout = '77s'; set search_path = "+leaked+"; commit"); err != nil {
		t.Fatalf("control: run the SETs in a committed transaction: %v", err)
	}
	var controlTimeout, controlSearchPath string
	if err := control.QueryRow(ctx, read).Scan(&controlTimeout, &controlSearchPath); err != nil {
		t.Fatalf("control: read the settings: %v", err)
	}
	if controlTimeout != "77s" || controlSearchPath != leaked {
		t.Fatalf("control: after a committed SET the connection reads %q and %q; want 77s and %q: the SETs do not survive a commit, so the row proves nothing", controlTimeout, controlSearchPath, leaked)
	}
}

// emptySchemaStore opens a store on a schema created empty in a database of the test's own on the
// BROKER_TEST_DATABASE_URL server (testdb.DatabaseOn, which drops the database when t ends), with
// params, extra connection parameters as raw query pairs, key=value (e.g. "pool_max_conns=4"),
// each replacing any pair of its key the server's URL holds. A test that migrates a set of its own
// needs an empty schema: a broker test's database, a copy of the migrated template
// (storetest.URL), already records the broker's real versions, which would pass over the test
// set's numbers as applied. The schema is the URL's search_path, a connection option, as
// storetest.URL sets it for every broker test. The database is the test's own because migrate
// holds the broker's migration lock (lockAndPin's pg_advisory_xact_lock(8330001)) to the end of
// each of its transactions, and an advisory lock's key is database-wide: in a database other tests
// migrated in, a row that makes migrate wait out a lock timeout would hold every other migration
// there behind it for that long.
func emptySchemaStore(t *testing.T, params ...string) *Store {
	t.Helper()
	const schema = "broker_migrate_test"
	databaseURL := testDatabaseURL(t, append([]string{"search_path=" + schema}, params...)...)
	ctx := context.Background()
	s, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the test schema: %v", err)
	}
	t.Cleanup(s.Pool.Close)
	// Postgres takes a search_path naming a schema that does not exist yet, and finds the schema
	// once it is made, so the schema is made over the store's own pool. A connection of its own
	// (adminExec) would send params' pool settings, such as pool_max_conns, which only a pool reads,
	// to the server as settings, and the server refuses them.
	if _, err := s.Pool.Exec(ctx, "create schema "+schema); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}
	return s
}

// randomSuffix is 16 random hex digits, for a name of the test's own on a server that other tests
// share.
func randomSuffix(t *testing.T) string {
	t.Helper()
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("random name: %v", err)
	}
	return hex.EncodeToString(suffix[:])
}

func adminExec(t *testing.T, databaseURL, statement string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// existingTables reports which of names exist on the store's search path.
func existingTables(t *testing.T, s *Store, names ...string) []string {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(),
		"select name from unnest($1::text[]) as name where to_regclass(name) is not null order by name", names)
	if err != nil {
		t.Fatalf("look for tables: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read tables: %v", err)
	}
	return found
}
