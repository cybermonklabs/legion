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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTouchedTablesOfEveryMigrationAreTablesTheSetCreates(t *testing.T) {
	if err := pgmigratetest.CheckTouchedTablesAreKnown(migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}

func TestTheFirstLockOfEveryMigrationTakesEachTableItLocksInAModeAnAutovacuumBlocks(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if err := pgmigratetest.CheckFirstLocksAgainstLocks(ctx, conn, migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateBoundsTheWaitForALockAnotherTransactionHolds(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	s.locking = pgmigrate.Locking{Timeout: 2 * time.Second, Deadline: testDeadline(t)}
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

func TestMigrateBoundsTheWaitOfItsFirstVersionTableStatement(t *testing.T) {
	const threeAttempts = 6 * time.Second
	earlier := "create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now())"
	for name, tc := range map[string]struct {
		table    string
		timeout  time.Duration
		attempts int
		release  bool
	}{
		"an earlier runner's table":                  {table: earlier, timeout: 100 * time.Millisecond, attempts: 3},
		"this runner's table":                        {table: "create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), " + pgmigrate.IdentityColumns + ")", timeout: 500 * time.Millisecond},
		"a holder that ends after the first attempt": {table: earlier, timeout: 100 * time.Millisecond, release: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := emptySchemaStore(t)
			fake := clocktest.New(time.Unix(0, 0).UTC())
			s.locking = pgmigrate.Locking{Timeout: tc.timeout, RetryBudget: threeAttempts, Clock: fake, Deadline: testDeadline(t)}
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
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
				t.Fatalf("migrate returned %v; want a lock-timeout error (SQLSTATE 55P03), Postgres cancelling it at the %s lock_timeout Pin sets", err, s.locking.Timeout)
			}
			if got, want := fake.Arms()-beginPauses, max(0, tc.attempts-1); got != want {
				t.Errorf("migrate armed %d retry pauses, want %d", got, want)
			}
			if tc.attempts == 0 {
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

func TestMigrateBeginsNoMigrationTransactionAfterAPausePastTheRunsBudget(t *testing.T) {
	const budget = 6 * time.Second
	set := fstest.MapFS{"migrations/0001_past_budget.up.sql": {Data: []byte("create table past_budget (id integer)")}}
	t.Run("a version-table step whose pause wakes past the end of the budget", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := emptySchemaStore(t)
		fake := clocktest.New(time.Unix(0, 0).UTC())
		var late atomic.Int64
		runner := clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(time.Duration(late.Load())) })
		s.locking = pgmigrate.Locking{Timeout: 100 * time.Millisecond, RetryBudget: budget, Clock: runner, Deadline: testDeadline(t)}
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
		s.locking = pgmigrate.Locking{RetryBudget: budget, Clock: fake, Deadline: testDeadline(t)}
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
		s.locking = pgmigrate.Locking{Timeout: 5 * time.Second, RetryBudget: budget, Clock: fake, Deadline: testDeadline(t)}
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
		if err := holder.QueryRow(ctx, "select exists (select from pg_locks where not granted and waitstart is not null and $1 = any(pg_blocking_pids(pid)))", int32(pid)).Scan(&waiting); err != nil {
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
	if _, err := s.Pool.Exec(ctx, "create schema "+schema); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}
	return withTestDeadline(t, s)
}

func withTestDeadline(t testing.TB, s *Store) *Store {
	s.SetLockingDeadlineForTest(testDeadline(t))
	return s
}

func testDeadline(t testing.TB) clock.Deadline {
	return pgmigrate.DeadlineForTest(testwait.GiveUpAt(t))
}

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
