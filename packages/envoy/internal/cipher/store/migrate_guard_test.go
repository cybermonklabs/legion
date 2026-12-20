package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/migrationid"
)

// Only synthetic sets and explicitly pinned historical setups use this seam.
// The exported embedded-set runner always applies the current-policy guard.
func (s *Store) migrateAll(ctx context.Context, fsys fs.FS) error {
	return s.migrate(ctx, fsys, nil)
}

// Cipher's numbered series is closed; new files take real UTC timestamp ids.
func TestMigrationSetTakesNumbersThenTimestamps(t *testing.T) {
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	versions := make(map[int]string, len(migrations))
	for _, migration := range migrations {
		versions[migration.Version] = migration.Name
	}
	if err := migrationid.Check(versions); err != nil {
		t.Fatal(err)
	}
}

// Every file in the broker's migrations directory reaches the runner;
// pgmigratetest.CheckEmbedsEveryFile says why that needs a test.
func TestEveryMigrationFileIsEmbedded(t *testing.T) {
	if err := pgmigratetest.CheckEmbedsEveryFile(migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}

// The runner's textual reading of which tables a migration touches is held to the broker's set
// too: every name it finds is a table the set itself creates.
func TestTouchedTablesOfEveryMigrationAreTablesTheSetCreates(t *testing.T) {
	if err := pgmigratetest.CheckTouchedTablesAreKnown(migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}

// The runner's first lock of every broker migration, applied in order to an empty schema,
// takes each existing table the migration locks in a mode an autovacuum blocks
// (pgmigratetest.CheckFirstLocksAgainstLocks).
func TestTheFirstLockOfEveryMigrationTakesEachTableItLocksInAModeAnAutovacuumBlocks(t *testing.T) {
	ctx := context.Background()
	s := preparedMigrationStore(t).store
	// The lock census applies SQL directly, so initialize the runner-owned version table before
	// it reaches the rights migration, which requires the complete application object set.
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := s.migrateTransactionalOn(ctx, s.locking.ForRun(), conn, nil, nil, nil); err != nil {
		t.Fatalf("prepare the version table for the migration lock census: %v", err)
	}
	if err := pgmigratetest.CheckFirstLocksAgainstLocks(ctx, conn, migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}

// The refresh reads before it writes. Waiting for the migration's actual lock request makes the
// old SHARE-to-ACCESS-EXCLUSIVE upgrade deadlock without relying on the index build's duration.
func TestMigration0063LetsAnInFlightRefreshFinishBeforeBuilding(t *testing.T) {
	ctx := testwait.Context(t)
	s := emptySchemaStore(t, "pool_max_conns=1")
	s.locking = pgmigrate.Locking{Timeout: testwait.Remaining(t, time.Second).Truncate(time.Millisecond)}
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	earlier, through63 := fstest.MapFS{}, fstest.MapFS{}
	for _, migration := range migrations {
		if migration.Version > 63 {
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + migration.Name)
		if err != nil {
			t.Fatal(err)
		}
		file := &fstest.MapFile{Data: data}
		through63["migrations/"+migration.Name] = file
		if migration.Version < 63 {
			earlier["migrations/"+migration.Name] = file
		}
	}
	if err := s.migrateAll(ctx, earlier); err != nil {
		t.Fatalf("migrate through 0062: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `insert into oauth_refresh_tokens
		(signature, request_id, request, expires_at)
		values ('refresh', 'family', '{}', now() + interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	var runnerPID uint32
	if err := s.Pool.QueryRow(ctx, "select pg_backend_pid()").Scan(&runnerPID); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	refresh, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer refresh.Rollback(context.Background())
	var active bool
	if err := refresh.QueryRow(ctx, `select active from oauth_refresh_tokens where signature = 'refresh'`).Scan(&active); err != nil || !active {
		t.Fatalf("read the live refresh token: active %t, error %v", active, err)
	}
	migrationCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var migrationErr error
	go func() {
		defer close(done)
		migrationErr = s.migrateAll(migrationCtx, through63)
	}()
	t.Cleanup(func() {
		cancel()
		refresh.Rollback(context.Background())
		<-done
	})
	testwait.Until(t, "0063 to queue behind the refresh's read", func() (bool, bool) {
		select {
		case <-done:
			t.Fatalf("migration finished without waiting for the refresh: %v", migrationErr)
		default:
		}
		var blocked bool
		if err := refresh.QueryRow(ctx, "select $1::int = any(pg_blocking_pids($2::int))",
			holder.PgConn().PID(), runnerPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if _, err := refresh.Exec(ctx, `update oauth_refresh_tokens set active = false where signature = 'refresh'`); err != nil {
		t.Fatalf("write after the refresh's read while 0063 waits: %v", err)
	}
	if err := refresh.Commit(ctx); err != nil {
		t.Fatalf("commit the refresh: %v", err)
	}
	testwait.Receive(t, "0063 to commit after the refresh", done)
	if migrationErr != nil {
		t.Fatalf("0063 beside a refresh: %v", migrationErr)
	}
	if err := s.Pool.QueryRow(ctx, `select active from oauth_refresh_tokens where signature = 'refresh'`).Scan(&active); err != nil || active {
		t.Fatalf("refresh update after migration: active %t, error %v", active, err)
	}
}

// A set with two files numbered 2 could apply one and pass over the other as already applied,
// so the explicit runner refuses it before it creates any table.
func TestMigrateRefusesTwoMigrationsSharingAVersionBeforeApplyingAny(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":  {Data: []byte("create table guard_first (id integer)")},
		"migrations/0002_second.up.sql": {Data: []byte("create table guard_second (id integer)")},
		"migrations/0002_third.up.sql":  {Data: []byte("create table guard_third (id integer)")},
	}

	err := s.migrateAll(ctx, set)
	left := existingTables(t, s, "guard_first", "guard_second", "guard_third", "broker_schema_migrations")
	if err == nil {
		t.Errorf("migrate accepted two migrations numbered 2 and reported success; the tables it left: %v", left)
	} else {
		for _, want := range []string{"0002_second.up.sql", "0002_third.up.sql", "version 2"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("migrate error = %q, want it to name %q", err, want)
			}
		}
	}
	if len(left) != 0 {
		t.Errorf("the refused set left %v behind; want nothing applied, not even the version table", left)
	}
}

// Serving refuses the first pending non-transactional file without applying it
// or a later file. Only the explicit runner completes the fixture.
func TestServingRefusesNonTransactionalAndLaterPendingMigrations(t *testing.T) {
	s := emptySchemaStore(t)
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":           {Data: []byte("create table guard_first (id integer)")},
		"migrations/20261201000000_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists guard_index on guard_first (id)")},
		"migrations/20261202000000_later.up.sql": {Data: []byte("create table guard_later (id integer)")},
	}
	if err := s.migrateAll(context.Background(), fstest.MapFS{"migrations/0001_first.up.sql": set["migrations/0001_first.up.sql"]}); err != nil {
		t.Fatalf("explicit fixture prefix: %v", err)
	}
	if err := checkServingSet(t, s, set); err == nil || !strings.Contains(err.Error(), "missing required migration 20261201000000 (20261201000000_index.up.sql)") {
		t.Fatalf("serving gate = %v, want the first pending concurrent migration", err)
	}
	if left := existingTables(t, s, "guard_first", "guard_index", "guard_later"); len(left) != 1 || left[0] != "guard_first" {
		t.Fatalf("serving left %v, want only the explicitly prepared transactional prefix", left)
	}
	var count int
	if err := s.Pool.QueryRow(context.Background(), "select count(*) from broker_schema_migrations").Scan(&count); err != nil || count != 1 {
		t.Fatalf("serving recorded %d migrations (%v), want only the explicit prefix", count, err)
	}
	if err := s.migrateAll(context.Background(), set); err != nil {
		t.Fatalf("explicit runner completes the set: %v", err)
	}
	if err := checkServingSet(t, s, set); err != nil {
		t.Fatalf("serving after explicit migration: %v", err)
	}
}

// A marked migration that is not a safe concurrent index is refused before an earlier
// transactional migration is applied by the explicit runner, the only one that builds it: a file of
// the closed numbered set, and any other.
func TestMigrateRefusesUnsafeNonTransactionalFilesBeforeApplyingAnything(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		run  func(*Store, fstest.MapFS) error
	}{
		"closed numbered file": {"migrations/0061_index.up.sql", func(s *Store, set fstest.MapFS) error {
			return s.migrateAll(context.Background(), set)
		}},
		"timestamped file": {"migrations/20261201000000_index.up.sql", func(s *Store, set fstest.MapFS) error {
			return s.migrateAll(context.Background(), set)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := emptySchemaStore(t)
			set := fstest.MapFS{
				"migrations/0001_first.up.sql": {Data: []byte("create table guard_first (id integer)")},
				tc.file:                        {Data: []byte("-- pgmigrate:non-transactional\ncreate index if not exists guard_index on guard_first (id)")},
			}
			err := tc.run(s, set)
			if err == nil || !strings.Contains(err.Error(), "migrations refused, none applied") {
				t.Fatalf("migrate = %v, want refusal before applying anything", err)
			}
			if left := existingTables(t, s, "guard_first", "broker_schema_migrations"); len(left) != 0 {
				t.Fatalf("refused set applied %v", left)
			}
		})
	}
}

// A broker migration whose lock another transaction holds gives up once the lock timeout runs
// out, naming itself, the lock and its holder, rather than waiting for as long as the holder lives
// with every broker request on that table queued behind it. The Store migrates under a 200 ms
// lock_timeout of its Locking, on the real clock, so the lock watch reads every 8 ms (a 25th of
// the Timeout) and names the lock before Postgres gives up; the error's Timeout says the bound was
// the Store's. TestTheBrokersMigrationsRunUnderProductionsLockTimeout holds production's own.
func TestMigrateBoundsTheWaitForALockAnotherTransactionHolds(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	s.locking = pgmigrate.Locking{Timeout: 200 * time.Millisecond}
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
	err = s.migrateAll(bounded, set)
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
//     timeout (Locking.RetryVersionTableLockTimeouts), so a holder that stays fails the run
//     once the Locking's RetryBudget has run out, here after three waits, and one
//     that ends after the first, as a pg_dump does, lets the run go on and apply its migration;
//   - on a table this runner created, the read of every recorded row, in its second transaction,
//     under ACCESS SHARE, which is not tried again: that transaction applies every migration.
//
// A run that gives up fails with a lock-timeout error (SQLSTATE 55P03) rather than wait for as
// long as the holder lives, and the error does not read as a refusal of the recorded rows.
//
// Each row's Store migrates under a Locking of its own. Its Timeout is a lock_timeout that
// Postgres counts as it counts production's 5 s: 100 ms, and 500 ms for this runner's table, whose
// wait the row must read in pg_stat_activity while it lasts. Its RetryBudget is 6 s, which the
// pauses of 2 s and 4 s reach for three attempts where an 8 s pause would pass it, where
// production's LockTimeoutRetryBudget would hold twenty. Its Clock is a fake, on which the runner
// pauses between attempts and reads what its timed-out attempts and pauses have spent of the
// budget: the test moves the fake past each pause once the runner has armed it
// LockTimeoutRetryPause << (n-1) past the fake's moment, so no row waits out a real pause, and
// each attempt's WARN names as spent what the test's moves add up to, 0s, 2s and then 6s (the
// attempts take no time on the fake), and the budget.
// TestTheBrokersMigrationsRunUnderProductionsLockTimeout holds production's lock_timeout.
//
// Control: remove the Pin call from lockAndPin, and nothing bounds the wait, so each row fails
// when the shared wait gives up, waiting for a WARN or for migrate to return. Remove the retry,
// and the two rows on an earlier runner's table fail waiting for the WARN of the first attempt,
// since that attempt's timeout then ends migrate. Pause for another span than
// LockTimeoutRetryPause << (n-1), on the wall clock, or not at all, and the same two rows fail
// waiting for the pause armed at its moment on the fake.
func TestMigrateBoundsTheWaitOfItsFirstVersionTableStatement(t *testing.T) {
	const threeAttempts = 6 * time.Second
	earlier := "create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now())"
	for name, tc := range map[string]struct {
		table string
		// timeout is the Timeout of the row's Locking, the lock_timeout the runner sets.
		timeout time.Duration
		// attempts is how many attempts the runner makes on the held table, each recorded by a
		// WARN, and 0 for a step it does not try again, which records none.
		attempts int
		release  bool
	}{
		"an earlier runner's table": {table: earlier, timeout: 100 * time.Millisecond, attempts: 3},
		// The row reads when its statement began waiting from pg_stat_activity, polled at
		// testwait's pace of 10 ms, and that read must land inside the wait, since no row names the
		// holder once Postgres has cancelled the statement: 500 ms gives the poll about fifty
		// readings, where 100 ms would give about ten.
		"this runner's table":                        {table: "create table broker_schema_migrations (version bigint primary key, applied_at timestamptz not null default now(), " + pgmigrate.IdentityColumns + ")", timeout: 500 * time.Millisecond},
		"a holder that ends after the first attempt": {table: earlier, timeout: 100 * time.Millisecond, release: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := emptySchemaStore(t)
			fake := clocktest.New(time.Unix(0, 0).UTC())
			s.locking = pgmigrate.Locking{Timeout: tc.timeout, RetryBudget: threeAttempts, Clock: fake}
			// pinned is how the runner's WARN for a lock attempt that timed out names the
			// lock_timeout it set for that attempt, as Pin sets it from the Store's Locking: the
			// runner's own record of the bound it waited under.
			pinned := " lock_timeout=" + strconv.FormatInt(s.locking.Timeout.Milliseconds(), 10) + "ms "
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
			if !tc.release {
				defer held.Rollback(ctx)
			}
			// The runner's WARNs, each its record of an attempt that gave up waiting for a lock:
			// which attempt, and the lock_timeout it had set for it. A holder that ends after the
			// first attempt lets go of the table once that attempt has given up on it, as a pg_dump
			// that ends between two attempts does; the runner logs the WARN as the attempt's
			// lock_timeout ends it, before its pause on the fake and its next attempt.
			logs := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
			set := fstest.MapFS{
				"migrations/0001_guard_first.up.sql": {Data: []byte("create table guard_first (id integer)")},
			}
			// awaitWARN waits for the runner's WARN that attempt n gave up waiting for the lock.
			awaitWARN := func(n int) string {
				return testwait.Next(t, "the runner's WARN that attempt "+strconv.Itoa(n)+" on the version table gave up waiting for the lock", logs.Stream(), func(line string) bool {
					return strings.Contains(line, "gave up waiting for a lock") && strings.Contains(line, " attempt="+strconv.Itoa(n)+" ")
				})
			}
			// movePastPause waits for the pause the runner arms on the fake after attempt n, which
			// ends LockTimeoutRetryPause << (n-1) past the moment the last move left the fake at (2 s
			// after the first attempt, 4 s after the second), and moves the fake there, so the runner
			// makes its next attempt. The pause is the one timer the runner arms on the fake before it
			// applies a migration.
			movePastPause := func(n int) {
				pause := fake.Now().Add(pgmigrate.LockTimeoutRetryPause << (n - 1))
				fake.AwaitArmedAt(t, "the runner's pause after attempt "+strconv.Itoa(n), pause)
				fake.Set(pause)
			}

			bounded := testwait.Context(t)
			migrated := make(chan error, 1)
			go func() { migrated <- s.migrateAll(bounded, set) }()
			if tc.release {
				first := awaitWARN(1)
				if !strings.Contains(first, pinned) {
					t.Errorf("the runner's WARN for its first attempt is %q; want it to name the lock_timeout it set,%s(the Store's Locking)", first, pinned)
				}
				if err := held.Rollback(ctx); err != nil {
					t.Fatalf("end the holder's transaction after the first attempt: %v", err)
				}
				movePastPause(1)
			}
			// A holder that stays makes every attempt but the last end in a pause.
			for n := 1; n < tc.attempts; n++ {
				awaitWARN(n)
				movePastPause(n)
			}
			// A step the runner does not try again records no WARN, so its wait is read on the
			// clock its lock_timeout runs on, PostgreSQL's: from when its statement began waiting
			// behind the holder (query_start) to the database's present once migrate has returned.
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
			// And the bound is the Store's Locking's Timeout, for every attempt the runner makes:
			// each attempt's WARN names it, what the attempts and pauses have spent of the budget
			// on the fake by then (the pauses before it: 0s, 2s, then 6s) and the Locking's
			// RetryBudget, the last says the runner fails, and the ones before it name their pause.
			var warned []string
			for line := range strings.Lines(logs.String()) {
				if strings.Contains(line, "gave up waiting for a lock") {
					warned = append(warned, line)
				}
			}
			if len(warned) != tc.attempts {
				t.Fatalf("the runner wrote %d WARNs of an attempt that gave up waiting for a lock, %q; want %d", len(warned), warned, tc.attempts)
			}
			for i, line := range warned {
				attempt := " attempt=" + strconv.Itoa(i+1) + " "
				spent := " spent=" + (pgmigrate.LockTimeoutRetryPause<<i - pgmigrate.LockTimeoutRetryPause).String() + " "
				budget := " budget=" + s.locking.RetryBudget.String() + " "
				last := i == len(warned)-1
				pause := pgmigrate.LockTimeoutRetryPause << i
				if !strings.Contains(line, attempt) || !strings.Contains(line, pinned) || !strings.Contains(line, spent) || !strings.Contains(line, budget) ||
					last != strings.Contains(line, "on its last attempt") || !last && !strings.Contains(line, " pause="+pause.String()+" ") {
					t.Errorf("the runner's WARN %d is %q; want%s,%s,%sand%s%s", i+1, line, attempt, spent, budget, pinned, map[bool]string{true: ", saying the runner fails", false: ", naming its pause " + pause.String()}[last])
				}
			}
			if tc.attempts == 0 {
				// On the database's clock, the wait lasted at least the Store's Timeout. It is a
				// lower bound, which no load on the runner or the database can fail, and a runner
				// that waits under a shorter lock_timeout than its Locking's fails it.
				// TestTheBrokersMigrationsRunUnderProductionsLockTimeout reads production's own.
				var ended time.Time
				if err := s.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&ended); err != nil {
					t.Fatalf("read the database's clock: %v", err)
				}
				if waited := ended.Sub(began); waited < s.locking.Timeout {
					t.Errorf("on the database's clock, migrate gave up %s after its statement began waiting, before %s: it ran under a shorter lock_timeout", waited, s.locking.Timeout)
				}
			}
			if pgmigrate.IsRefusal(err) || strings.Contains(err.Error(), "migrations refused") {
				t.Errorf("migrate = %v; a lock timeout reads as a refusal of the recorded rows, whose remedy is a reset", err)
			}
			if left := existingTables(t, s, "guard_first"); len(left) != 0 {
				t.Errorf("the run that gave up committed %v; want its whole transaction rolled back", left)
			}
		})
	}
}

// A Store that Open gave migrates under production's lock discipline, the zero pgmigrate.Locking,
// whose lock_timeout is pgmigrate.LockTimeout, 5 s, which Postgres shows as 5s: each migration's
// statements run under Exec's pin of it, and the runner's own statements on its version table run
// under lockAndPin's. The rows that wait out a lock timeout set a shorter Timeout on their Store
// and read that one (TestMigrateBoundsTheWaitOfItsFirstVersionTableStatement,
// TestMigrateBoundsTheWaitForALockAnotherTransactionHolds and
// TestMigrateLockWatchSignsInWithAFreshToken), so this row is what holds production's: an Open
// that gives the Store another Locking, or a runner whose Exec or lockAndPin pins another
// lock_timeout for that Locking, fails it. The migration reads the setting its statements run
// under, and a transaction of the test's own reads the one lockAndPin pins for the Store's
// Locking; neither waits for any lock.
func TestTheBrokersMigrationsRunUnderProductionsLockTimeout(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	set := fstest.MapFS{
		"migrations/0001_lock_timeout_probe.up.sql": {Data: []byte("create table lock_timeout_probe as select current_setting('lock_timeout') as pinned")},
	}
	if err := s.migrateAll(ctx, set); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var pinned string
	if err := s.Pool.QueryRow(ctx, "select pinned from lock_timeout_probe").Scan(&pinned); err != nil {
		t.Fatalf("read the probe: %v", err)
	}
	if pinned != "5s" {
		t.Errorf("a migration of a Store that Open gave ran under lock_timeout %q; want 5s, pgmigrate.LockTimeout (%s)", pinned, pgmigrate.LockTimeout)
	}
	var versionTablePinned string
	if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockAndPin(ctx, s.locking, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "select current_setting('lock_timeout')").Scan(&versionTablePinned)
	}); err != nil {
		t.Fatalf("read the lock_timeout lockAndPin pins: %v", err)
	}
	if versionTablePinned != "5s" {
		t.Errorf("lockAndPin, which bounds the runner's own statements on its version table, pinned lock_timeout %q for the Locking of a Store that Open gave; want 5s, pgmigrate.LockTimeout (%s)", versionTablePinned, pgmigrate.LockTimeout)
	}
}

// A guard row that makes migrate wait out a lock timeout holds the broker's migration lock
// (lockAndPin's pg_advisory_xact_lock(8330001)) for all of that wait, and an advisory lock's key
// is database-wide. So such a row migrates in a database of its own (emptySchemaStore), and a
// broker migration in another database of the server, as every other test's is (testDatabaseURL,
// storetest.URL), does not queue behind it. Here a holder takes that lock in an open transaction
// on the database emptySchemaStore gives, and a migration of a fresh schema of another database
// must return while the holder still holds the lock. The row fails as soon as it reads the
// migration's backend waiting on a lock behind the holder. The control holds the lock on the
// migration's own database: there the migration is read waiting behind the holder, and returns
// once the holder ends, so the reading sees a wait where there is one.
func TestAGuardRowsLockWaitHoldsUpNoOtherBrokersMigration(t *testing.T) {
	t.Run("a holder on a guard row's database", func(t *testing.T) {
		ctx := context.Background()
		s := emptySchemaStore(t)
		held, holderPID := holdMigrationLock(t, s.Pool.Config().ConnConfig)
		defer held.Rollback(ctx)
		migration := migrateAFreshSchema(t, testDatabaseURL(t))
		got := testwait.Until(t, "the other database's migration to return or to wait behind the holder", migration.reading(t, holderPID))
		if got.Waiting != "" {
			t.Fatalf("the migration of schema %s of another database waits behind the holder (pid %d) of the broker's migration lock on the database emptySchemaStore gave: %s", migration.schema, holderPID, got.Waiting)
		}
		if got.Err != nil {
			t.Fatalf("migrate schema %s of another database: %v", migration.schema, got.Err)
		}
		var holds bool
		if err := held.QueryRow(ctx, `select exists (select from pg_locks
			where locktype = 'advisory' and pid = pg_backend_pid() and objid = 8330001 and granted)`).Scan(&holds); err != nil {
			t.Fatalf("read the holder's locks: %v", err)
		}
		if !holds {
			t.Fatal("the holder no longer holds the broker's migration lock, so the migration's return proves nothing")
		}
	})
	t.Run("control: a holder on the migration's own database", func(t *testing.T) {
		ctx := context.Background()
		own := testDatabaseURL(t)
		config, err := pgx.ParseConfig(own)
		if err != nil {
			t.Fatalf("parse the test database's URL: %v", err)
		}
		held, holderPID := holdMigrationLock(t, config)
		defer held.Rollback(ctx)
		migration := migrateAFreshSchema(t, own)
		got := testwait.Until(t, "the migration to return or to wait behind the holder", migration.reading(t, holderPID))
		if got.Returned {
			t.Fatalf("the migration of schema %s returned (%v) while a holder on its own database held the broker's migration lock: the reading never saw it wait, so it cannot tell a wait from none", migration.schema, got.Err)
		}
		t.Logf("the migration waits behind the holder (pid %d): %s", holderPID, got.Waiting)
		if err := held.Rollback(ctx); err != nil {
			t.Fatalf("end the holder's transaction: %v", err)
		}
		if err := testwait.Receive(t, "the migration to return once the holder ended", migration.done); err != nil {
			t.Fatalf("migrate schema %s once the holder ended: %v", migration.schema, err)
		}
	})
}

// A broker run's step on broker_schema_migrations spends the run's retry budget only in its
// attempts that time out and the pauses between them, a pause that wakes past the end of the
// budget ends that step with its last error, so migrateAll begins no migration transaction, and the
// migration transaction, which no retry begins, is cut at what is left of the budget when it
// begins (pgmigrate.Locking.BeforeStep).
//
// In the first row a holder takes ACCESS EXCLUSIVE on an earlier runner's
// broker_schema_migrations, so the step's ALTER TABLE times out at the Store's 100 ms
// lock_timeout. The test moves the Store's fake clock past the pause of 2 s after the first
// attempt, ends the holder once the second attempt has timed out too, and wakes the pause of 4 s
// after it a second late, as a pause on the wall clock wakes after its moment: once the runner has
// armed that pause, the test sets the runner's clock a second ahead of the fake
// (clocktest.WithNow), then moves the fake to the pause's moment, 6 s, so the runner reads 7 s
// whenever it wakes. The pauses then spent 7 s of the budget of 6 s, past its end, so the step
// makes no third attempt: migrateAll returns its second attempt's lock timeout (SQLSTATE 55P03),
// after 2 attempts, and the next run applies the migrations. The table still lacks the identity
// columns the ALTER adds, the set's table does not exist, and broker_schema_migrations records
// nothing. The row once moved the fake alone to 7 s, which flaked: that move fires the pause at
// 6 s, and the runner can read the fake there before the move goes on to 7 s, so on a loaded
// machine the pause was charged 4 s, the budget was spent exactly, and the step made a third
// attempt.
//
// In the second row a holder takes the broker's migration lock (holdMigrationLock), which the step
// waits for without bound; once the step waits behind it, the test moves the fake clock ten
// minutes on and ends the holder, and the step commits on its first attempt. That attempt spent
// none of the budget, however long it waited, so the migration transaction runs: migrateAll returns
// nil and both tables exist. A budget that counted the time since the run began fails that row.
//
// The third row begins as the second, and a reader holds ACCESS SHARE on a table pre, which the
// set's one migration alters. The migration's ALTER, under a lock_timeout of 5 s, waits behind
// the reader; once it does, the test moves the fake clock a second on, which fires the lock
// watch's next reading, waits for that reading to return (the watch arms its next tick only
// then), and ends the reader, and the ALTER applies: migrateAll returns nil and pre has its new
// column. The migration transaction's cut is what is left of the budget when it begins, 6 s after
// the ten minutes, so the watch leaves the wait alone.
//
// Controls: let the retry start one more attempt after a pause that woke past the end of the
// budget, and the first row fails: the third attempt, the holder gone, adds the identity columns
// and commits, and the migration transaction then runs, so migrateAll returns nil and the set's
// table exists. Remove the BeforeStep call from migrateTransactionalOn, and the third row fails:
// the transaction then runs under the cut of the version-table step's attempt, ten minutes behind,
// and the watch's reading cancels the ALTER's wait, so migrateAll returns the
// *pgmigrate.LockTimeoutError of that cut.
func TestMigrateBeginsNoMigrationTransactionAfterAPausePastTheRunsBudget(t *testing.T) {
	const budget = 6 * time.Second
	set := fstest.MapFS{"migrations/0001_past_budget.up.sql": {Data: []byte("create table past_budget (id integer)")}}
	t.Run("a version-table step whose pause wakes past the end of the budget", func(t *testing.T) {
		ctx := context.Background()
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
		go func() { done <- s.migrateAll(testwait.Context(t), set) }()
		// The pause the runner arms on the fake after each timed-out attempt is its one timer
		// there before the migration transaction.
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
		t.Logf("migrate returned: %v", err)
		var pgErr *pgconn.PgError
		if err == nil || !strings.HasPrefix(err.Error(), "after 2 attempts: ") || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Errorf("migrate returned %v, want the second attempt's lock timeout (SQLSTATE 55P03), after 2 attempts", err)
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
		ctx := context.Background()
		s := emptySchemaStore(t)
		fake := clocktest.New(time.Unix(0, 0).UTC())
		s.locking = pgmigrate.Locking{RetryBudget: budget, Clock: fake}
		held, holderPID := holdMigrationLock(t, s.Pool.Config().ConnConfig)
		defer held.Rollback(ctx)
		done := make(chan error, 1)
		go func() { done <- s.migrateAll(ctx, set) }()
		testwait.Until(t, "the version-table step to wait behind the holder", func() (bool, bool) {
			select {
			case err := <-done:
				t.Fatalf("migrate returned before it waited behind the holder: %v", err)
			default:
			}
			var waits bool
			if err := s.Pool.QueryRow(ctx, "select exists (select from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))", int32(holderPID)).Scan(&waits); err != nil {
				t.Fatalf("read the backends waiting behind the holder: %v", err)
			}
			return waits, waits
		})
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
		ctx := context.Background()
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
		held, holderPID := holdMigrationLock(t, s.Pool.Config().ConnConfig)
		defer held.Rollback(ctx)
		alter := fstest.MapFS{"migrations/0001_pre_c.up.sql": {Data: []byte("alter table pre add column c integer")}}
		done := make(chan error, 1)
		go func() { done <- s.migrateAll(ctx, alter) }()
		// waitsBehind waits until a backend waits behind pid's: the version-table step behind the
		// migration lock's holder, then the migration's ALTER behind the reader.
		waitsBehind := func(what string, pid uint32) {
			testwait.Until(t, what, func() (bool, bool) {
				select {
				case err := <-done:
					t.Fatalf("migrate returned before %s: %v", what, err)
				default:
				}
				var waits bool
				if err := s.Pool.QueryRow(ctx, "select exists (select from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))", int32(pid)).Scan(&waits); err != nil {
					t.Fatalf("read the backends waiting behind pid %d: %v", pid, err)
				}
				return waits, waits
			})
		}
		waitsBehind("the version-table step to wait behind the migration lock's holder", holderPID)
		fake.Advance(10 * time.Minute)
		if err := held.Rollback(ctx); err != nil {
			t.Fatalf("end the migration lock's holder: %v", err)
		}
		waitsBehind("the migration's ALTER to wait behind the reader", readerConn.PgConn().PID())
		// The move fires the lock watch's next reading. The watch arms its next tick, at most
		// 200 ms on, only once that reading has returned, so the reader ends only after the watch
		// has read the ALTER's wait.
		moved := fake.Now().Add(time.Second)
		fake.Set(moved)
		testwait.Until(t, "the lock watch's reading after the move to return, or migrate", func() (bool, bool) {
			select {
			case err := <-done:
				done <- err
				return true, true
			default:
			}
			for _, at := range fake.Armed() {
				if at.After(moved) && !at.After(moved.Add(200*time.Millisecond)) {
					return true, true
				}
			}
			return false, false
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

// holdMigrationLock takes the broker's migration lock, the advisory lock lockAndPin takes, in a
// transaction it begins on a connection of its own to config's database, and answers that
// transaction and its backend's pid. The caller ends the transaction; the connection is closed
// when t ends.
func holdMigrationLock(t *testing.T, config *pgx.ConnConfig) (pgx.Tx, uint32) {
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
	return held, conn.PgConn().PID()
}

// schemaMigration is a broker migration of a fresh schema of a test database, running in a
// goroutine of its own (migrateAFreshSchema).
type schemaMigration struct {
	// databaseURL is the database it migrates in, which reading watches from.
	databaseURL string
	// schema is the schema it migrates, and the application_name of its connections, by which
	// pg_stat_activity tells them from every other test's.
	schema string
	// done receives what MigrateAll returned.
	done chan error
}

// migrateAFreshSchema creates a fresh administrator-owned schema in databaseURL's database and
// runs a synthetic migration set there. The set needs the same database-wide migration lock
// but contains no application rights migration. The administrator-only Store closes when t
// ends; its URL keeps every unrelated query pair.
func migrateAFreshSchema(t *testing.T, databaseURL string) schemaMigration {
	t.Helper()
	schema := "broker_fresh_migration_" + randomSuffix(t)
	adminExec(t, databaseURL, "create schema "+pgx.Identifier{schema}.Sanitize())
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database's URL does not parse")
	}
	// databaseURL is testdb.DatabaseOn's, whose path is the database's name alone.
	database := strings.TrimPrefix(parsed.Path, "/")
	s, err := Open(context.Background(), testdb.DatabaseURL(*parsed, database, "search_path="+schema, "application_name="+schema))
	if err != nil {
		t.Fatalf("open schema %s of the test database: %v", schema, err)
	}
	t.Cleanup(s.Close)
	migration := schemaMigration{databaseURL: databaseURL, schema: schema, done: make(chan error, 1)}
	set := fstest.MapFS{
		"migrations/0001_probe.up.sql": {Data: []byte("create table migration_lock_probe (id integer)")},
	}
	go func() { migration.done <- s.migrateAll(context.Background(), set) }()
	return migration
}

// migrationReading is one look at a schemaMigration: whether it had returned, and what it
// returned, or else which of its backends wait on a lock behind the holder, as pg_stat_activity
// shows them ("" for none).
type migrationReading struct {
	Returned bool
	Err      error
	Waiting  string
}

// reading answers a read for testwait.Until that holds once the migration has returned or one of
// its backends waits on a lock behind holderPID's backend: on a lock that backend holds, or on one
// that a backend already counted holds or is ahead of it for. That is the query
// storetest.LockWaitersBehind runs, which this package cannot import (storetest imports it). It
// reads on a connection of its own to the migration's database, closed when t ends;
// pg_stat_activity and pg_blocking_pids see the backends of every database on the server.
func (m schemaMigration) reading(t *testing.T, holderPID uint32) func() (migrationReading, bool) {
	t.Helper()
	ctx := context.Background()
	watch, err := pgx.Connect(ctx, m.databaseURL)
	if err != nil {
		t.Fatalf("connect the watch: %v", err)
	}
	t.Cleanup(func() { watch.Close(context.Background()) })
	return func() (migrationReading, bool) {
		select {
		case err := <-m.done:
			return migrationReading{Returned: true, Err: err}, true
		default:
		}
		var waiting string
		if err := watch.QueryRow(ctx, `with recursive waiting(pid) as (
				select pid from pg_stat_activity where $1 = any(pg_blocking_pids(pid))
				union
				select a.pid from pg_stat_activity a, waiting w where w.pid = any(pg_blocking_pids(a.pid))
			)
			select coalesce(string_agg(format('pid %s of %s on database %s waits on a lock of type %s in: %s',
				a.pid, a.application_name, a.datname,
				(select string_agg(l.locktype, ', ') from pg_locks l where l.pid = a.pid and not l.granted), a.query), '; ' order by a.pid), '')
			from pg_stat_activity a join waiting w on w.pid = a.pid
			where a.application_name = $2`, int32(holderPID), m.schema).Scan(&waiting); err != nil {
			t.Fatalf("read the backends waiting behind pid %d: %v", holderPID, err)
		}
		return migrationReading{Waiting: waiting}, waiting != ""
	}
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
		"control: this runner's table": "create table broker_schema_migrations (version bigint primary key, applied_at timestamptz not null default now(), " + pgmigrate.IdentityColumns + ")",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := emptySchemaStore(t)
			if _, err := s.Pool.Exec(ctx, table); err != nil {
				t.Fatalf("create the version table: %v", err)
			}
			set := fstest.MapFS{"migrations/0001_lock_probe.up.sql": {Data: []byte(
				"create table lock_probe as select count(*) as held from pg_locks where relation = 'broker_schema_migrations'::regclass and mode = 'AccessExclusiveLock' and granted")}}
			if err := s.migrateAll(ctx, set); err != nil {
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
	if err := s.migrateAll(ctx, set); err != nil {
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

// emptySchemaStore opens an administrator Store on an empty schema in a database of the test's
// own. It is for synthetic runner sets and historical numbered SQL, which do not run the rights
// migration; shipped-set tests use preparedMigrationStore instead. The schema is made through a
// separate administrator connection before the Store opens. Params are raw query pairs, and the
// startup search_path survives the runner's session resets. Each database is separate because a
// migration's advisory lock is database-wide.
func emptySchemaStore(t *testing.T, params ...string) *Store {
	t.Helper()
	const schema = "broker_migrate_test"
	databaseURL := testdb.DatabaseOn(t, testServerURL(t), "", "broker_migrate_test", append([]string{"search_path=" + schema}, params...)...)
	ctx := context.Background()
	adminExec(t, databaseURL, "create schema "+pgx.Identifier{schema}.Sanitize())
	s, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the test schema: %v", err)
	}
	t.Cleanup(s.Close)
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

// adminExec runs fixture setup through an explicit administrator URL. Parse pool configuration
// first so pgxpool-only URL parameters are not sent to PostgreSQL as session settings.
func adminExec(t *testing.T, databaseURL, statement string) {
	t.Helper()
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("the administrator URL does not parse")
	}
	conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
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
