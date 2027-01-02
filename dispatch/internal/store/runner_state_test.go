package store

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

var thingsBase = fstest.MapFS{
	"migrations/0001_things.up.sql": {Data: []byte("create table things (id integer, kind text)")},
}

func migratedToOne(t *testing.T) (*Store, string) {
	t.Helper()
	store := openEmptyTestStore(t)
	if err := store.migrate(context.Background(), thingsBase); err != nil {
		t.Fatalf("migrate to 0001: %v", err)
	}
	return store, store.Pool.Config().ConnString()
}

func schemaVersion(t *testing.T, store *Store) int {
	t.Helper()
	var version int
	if err := store.Pool.QueryRow(context.Background(), "select coalesce(max(version), 0) from schema_migrations").Scan(&version); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return version
}

func TestRunnerPinsStringSyntaxAfterAnEarlierMigrationChangesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, url := migratedToOne(t)
	if _, err := store.Pool.Exec(ctx, "insert into things (id, kind) values (1, 'good'), (2, 'good'), (3, 'good')"); err != nil {
		t.Fatal(err)
	}
	note := &fstest.MapFile{Data: []byte(`alter table things add column note text default 'a\'';update things set id = -id;--'`)}
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_strings_off.up.sql": {Data: []byte("set standard_conforming_strings = off")},
		"migrations/0003_things_note.up.sql": note,
	}
	runner := storeWithPool(t, url, poolOf(1))
	if err := runner.migrate(ctx, set); err != nil {
		t.Fatalf("migrate the set: %v", err)
	}
	var updated int
	if err := store.Pool.QueryRow(ctx, "select count(*) from things where id < 0").Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if updated != 0 {
		t.Errorf("the runner updated %d rows of things: it read 0003 with standard_conforming_strings off", updated)
	}
}

const storedCodeFixture = `
create type mood as enum ('calm', 'busy');
create schema sp_1792;
create domain sp_1792.mood as text check (value <> 'x');
create table sp_default (id int, sp text default set_config('search_path', 'sp_1792, public', false));
insert into sp_default (id, sp) values (0, 'given');
create table sp_check (id int, constraint sp_check_sets check (set_config('search_path', 'sp_1792, public', false) is not null));
create domain sp_domain as int check (set_config('search_path', 'sp_1792, public', false) is not null);
create table sp_domained (v sp_domain);
create domain sp_domdef as text default set_config('search_path', 'sp_1792, public', false);
create table sp_domdefed (id int, sp sp_domdef);
`

func TestRunnerResolvesNamesAfterStoredCodeChangesTheSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sessionUser := "sa_" + randomDatabaseSuffix(t)
	const searchPathRead, searchPathChanged = "current_setting('search_path')", "sp_1792, public"
	for _, row := range []struct {
		name          string
		role          string
		fixture       string
		write         string
		read, changed string
	}{
		{name: "an insert that runs a column default", write: "insert into sp_default (id) values (1)", read: searchPathRead, changed: searchPathChanged},
		{name: "an update that sets a column to its default", write: "update sp_default set sp = default", read: searchPathRead, changed: searchPathChanged},
		{name: "an insert that runs a check constraint", write: "insert into sp_check values (1)", read: searchPathRead, changed: searchPathChanged},
		{name: "an insert that runs a domain check", write: "insert into sp_domained values (1)", read: searchPathRead, changed: searchPathChanged},
		{name: "an insert that runs a domain default", write: "insert into sp_domdefed (id) values (1)", read: searchPathRead, changed: searchPathChanged},
		{
			name: "an insert that runs a column default that sets session_authorization",
			role: sessionUser,
			fixture: "create schema " + sessionUser + "; create domain " + sessionUser + ".mood as text check (value <> 'x'); " +
				"create table sp_session (id int, sp text default set_config('session_authorization', '" + sessionUser + "', false));",
			write: "insert into sp_session (id) values (1)", read: "session_user::text", changed: sessionUser,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := func() (*Store, string) {
				t.Helper()
				store, url := migratedToOne(t)
				if _, err := store.Pool.Exec(ctx, "insert into things (id, kind) values (1, 'good'), (2, 'good'), (3, 'good');"+storedCodeFixture+row.fixture); err != nil {
					t.Fatalf("load the fixture: %v", err)
				}
				return store, url
			}
			store, url := database()
			if row.role != "" {
				if _, err := store.Pool.Exec(ctx, "create role "+row.role+" nologin superuser"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if _, err := store.Pool.Exec(context.Background(), "drop role "+row.role); err != nil {
						t.Errorf("drop role %s: %v", row.role, err)
					}
				})
			}
			base := thingsBase["migrations/0001_things.up.sql"]
			write := &fstest.MapFile{Data: []byte(row.write)}
			set := fstest.MapFS{
				"migrations/0001_things.up.sql":      base,
				"migrations/0002_stored_code.up.sql": write,
				"migrations/0003_things_mood.up.sql": {Data: []byte("alter table things add column c mood default 'calm'")},
			}
			relfilenode := func() uint32 {
				t.Helper()
				var node uint32
				if err := store.Pool.QueryRow(ctx, "select relfilenode from pg_class where oid = 'public.things'::regclass").Scan(&node); err != nil {
					t.Fatalf("read the relfilenode of things: %v", err)
				}
				return node
			}
			before := relfilenode()

			if err := storeWithPool(t, url, poolOf(1)).migrate(ctx, set); err != nil {
				t.Fatalf("migrate the set: %v", err)
			}
			if version := schemaVersion(t, store); version != 3 {
				t.Fatalf("schema version %d after the runner, want 3", version)
			}
			var columnType string
			if err := store.Pool.QueryRow(ctx, `select format('%I.%I', n.nspname, t.typname) from pg_attribute a
				join pg_type t on t.oid = a.atttypid join pg_namespace n on n.oid = t.typnamespace
				where a.attrelid = 'public.things'::regclass and a.attname = 'c'`).Scan(&columnType); err != nil {
				t.Fatalf("read the type of things.c: %v", err)
			}
			if columnType != "public.mood" {
				t.Errorf("things.c has the type %s, want public.mood", columnType)
			}
			if after := relfilenode(); after != before {
				t.Errorf("the relfilenode of things went from %d to %d: Postgres rewrote the table", before, after)
			}

			_, controlURL := database()
			control := storeWithPool(t, controlURL, poolOf(1))
			controlWrite := &fstest.MapFile{Data: []byte(
				"create table public.sp_capture (value text); " + row.write +
					"; insert into public.sp_capture (value) select " + row.read)}
			if err := control.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": base, "migrations/0002_stored_code.up.sql": controlWrite}); err != nil {
				t.Fatalf("control: migrate 0002 alone: %v", err)
			}
			var value string
			if err := control.Pool.QueryRow(ctx, "select value from public.sp_capture").Scan(&value); err != nil {
				t.Fatalf("control: read the captured setting: %v", err)
			}
			if value != row.changed {
				t.Errorf("control: 0002 captured %q, want %q: the stored code did not change the session, so the row proves nothing", value, row.changed)
			}
		})
	}
}

func migrationsThrough(t testing.TB, version int) fstest.MapFS {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number > version {
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	return set
}

func holdLock(t *testing.T, store *Store, table, mode string) uint32 {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Rollback(context.Background()) })
	if _, err := held.Exec(ctx, "lock table "+table+" in "+mode+" mode"); err != nil {
		t.Fatal(err)
	}
	return holder.PgConn().PID()
}

func migrationBefore(t *testing.T, version int) int {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number < version && number > before {
			before = number
		}
	}
	if before == 0 {
		t.Fatalf("no embedded migration sorts before %d", version)
	}
	return before
}

func readMigrationText(t *testing.T, name string) string {
	t.Helper()
	text, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(text)
}

func waitForQueuedLock(t *testing.T, store *Store, key int64, relation, mode string) uint32 {
	t.Helper()
	ctx := context.Background()
	return testwait.Until(t, fmt.Sprintf("the runner's backend to queue for %s's %s", relation, mode), func() (uint32, bool) {
		var pid int32
		if err := store.Pool.QueryRow(ctx, `
			select coalesce((select pid from pg_locks where relation = $2::regclass and mode = $3 and not granted
				and database = (select oid from pg_database where datname = current_database())
				and pid in (`+runnerBackend+`) limit 1), 0)
		`, key, relation, mode).Scan(&pid); err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		return uint32(pid), pid != 0
	})
}

func applyMigrationsAsync(t *testing.T, ctx context.Context, db *Store, from, through int) chan []migrationAttempt {
	t.Helper()
	migrations := shippedMigrations(t)
	migrated := make(chan []migrationAttempt, 1)
	go func() {
		var attempts []migrationAttempt
		for _, migration := range migrations {
			if migration.Version < from || migration.Version > through {
				continue
			}
			_, err := db.applyMigrationOnce(ctx, db.locking, migrations, migration, nil, true)
			attempts = append(attempts, migrationAttempt{migration.Name, err})
			if err != nil {
				break
			}
		}
		migrated <- attempts
	}()
	return migrated
}

func openWriteTx(t *testing.T, ctx context.Context, db *Store, name string) (*pgx.Conn, pgx.Tx) {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the %s: %v", name, err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the %s: %v", name, err)
	}
	return conn, tx
}

func requireMigrationsApplied(t *testing.T, attempts []migrationAttempt, want int, kind string) {
	t.Helper()
	applied := 0
	for _, a := range attempts {
		switch state := ReadSQLState(a.err); {
		case a.err == nil:
			applied++
			t.Logf("%s applied beside both writes", a.name)
		case state.Is(pgerrcode.LockNotAvailable):
			t.Errorf("%s gave up on its lock wait (%s) beside the two writes: %v", a.name, pgerrcode.LockNotAvailable, a.err)
		case state.Is(pgerrcode.DeadlockDetected):
			t.Errorf("%s deadlocked (%s) with the two writes: %v", a.name, pgerrcode.DeadlockDetected, a.err)
		default:
			t.Errorf("apply %s beside the two writes: %v", a.name, a.err)
		}
	}
	if applied != want {
		t.Errorf("%d of the %d %s applied", applied, want, kind)
	}
}

func theRunnersPause(fake *clocktest.Fake, move bool) time.Duration {
	var pause time.Duration
	fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		for attempt := 1; attempt < threeAttemptCount; attempt++ {
			if due := now.Add(retryPause(attempt)); slices.ContainsFunc(armed, due.Equal) {
				pause = retryPause(attempt)
				return due, move
			}
		}
		return now, false
	})
	return pause
}

type migrationAttempt struct {
	name string
	err  error
}

func TestMigrateSkipsVersionRecordedOutsideTheRunner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	files := baselineRunnerOrdinarySet(false)
	if err := store.migrateThrough(ctx, files, 20); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into schema_migrations (version) values (25)`); err != nil {
		t.Fatalf("record version 25 by hand: %v", err)
	}
	recordedAt := readVersionRows(t, store)[2].At
	if err := store.migrate(ctx, files); err != nil {
		t.Fatalf("migrate past a hand-recorded version: %v", err)
	}
	if created := existingTables(t, store, baselineRunnerTable(25)); len(created) != 0 {
		t.Errorf("the run applied hand-recorded version 25: it created %v", created)
	}
	rows := readVersionRows(t, store)
	if got, want := versionsOfRows(rows), []int64{10, 20, 25, 30, 50, 60, 80}; !slices.Equal(got, want) {
		t.Fatalf("recorded versions = %v, want %v", got, want)
	}
	if !rows[2].At.Equal(recordedAt) {
		t.Errorf("version 25 applied_at changed from %s to %s; the runner re-recorded it", recordedAt, rows[2].At)
	}
}
