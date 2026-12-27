package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// upkeepGauge is a fixed gauge's file every guard of a rebuild admits at the default settings: 90
// GiB free of 100, and 1.6 of 16 cores busy a minute ago, beside a 4-worker build's 5.
const upkeepGauge = `{"quota_bytes":107374182400,"used_bytes":10737418240,"current_cores":16,
	"samples":[{"age":"1m","utilization":0.1,"reserved_cores":16}]}`

// upkeepTable creates public.<name>: 300 rows of three-dimension vectors with autovacuum off and
// vacuum_index_cleanup already off, so the index upkeep's first sight of its HNSW index,
// <name>_all, makes it due at once (R6), and that index.
func upkeepTable(t *testing.T, database *store.Store, name string) {
	t.Helper()
	ident := pgx.Identifier{name}.Sanitize()
	for _, statement := range []string{
		`create table ` + ident + ` (id serial primary key, embedding vector(3))
			with (autovacuum_enabled = false, vacuum_index_cleanup = off)`,
		`insert into ` + ident + ` (embedding) select array[random(), random(), random()]::vector from generate_series(1, 300)`,
		`create index ` + pgx.Identifier{name + "_all"}.Sanitize() + ` on ` + ident + ` using hnsw (embedding vector_l2_ops)`,
		`analyze ` + ident,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// upkeepPasses is how many rows duty_passes holds for the index upkeep's lease, its name's and
// its period's, and the latest boundary they record.
func upkeepPasses(t *testing.T, database *store.Store) (rows int, latest time.Time) {
	t.Helper()
	var boundary *time.Time
	if err := database.Pool.QueryRow(context.Background(), `select count(*), max(boundary) from duty_passes
		where lease = $1 or starts_with(lease, $1 || '/')`, indexupkeep.Lease).Scan(&rows, &boundary); err != nil {
		t.Fatalf("read the index upkeep's duty_passes rows: %v", err)
	}
	if boundary != nil {
		latest = *boundary
	}
	return rows, latest
}

// TestAServerStartsTheIndexUpkeepLoopUnderItsLease: a server with the fixed gauge and one named
// table, whose HNSW index its option makes due at once, runs the index upkeep's leased pass from
// its start: it logs the rebuild's start for that table, with the settings' 4 workers and its
// build memory, records its passes under the lease index-upkeep in duty_passes, and completes the
// rebuild on its maintenance connection.
func TestAServerStartsTheIndexUpkeepLoopUnderItsLease(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	upkeepTable(t, database, "upkept")
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Binary: binary, Env: map[string]string{
		"DISPATCH_INDEX_UPKEEP_TABLES":        "public.upkept",
		"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY":  "64MB",
		"DISPATCH_TEST_DATABASE_GAUGE_FILE":   writeFile(t, "gauge.json", upkeepGauge),
		"DISPATCH_TEST_INDEX_UPKEEP_INTERVAL": "1s",
	}})
	process.waitHealthy(t)
	started := testwait.Until(t, "the index upkeep's start of public.upkept_all's rebuild", func() (withOutput[string], bool) {
		lines := process.logLines(`msg="`+indexupkeep.LineStarted+`"`, "statement=rebuild", "index=public.upkept_all")
		if len(lines) == 0 {
			return readWith("no start line yet", process.Output), false
		}
		return readWith(lines[0], process.Output), true
	}).read
	attributes := logAttributes(started)
	if attributes["table"] != "public.upkept" || attributes["workers"] != strconv.Itoa(indexupkeep.DefaultBuildWorkers) || attributes["memory"] != "64MB" {
		t.Errorf("the start line names table %q, workers %q and memory %q, want public.upkept, the default %d workers and 64MB: %s",
			attributes["table"], attributes["workers"], attributes["memory"], indexupkeep.DefaultBuildWorkers, started)
	}
	testwait.Until(t, "the rebuild of public.upkept_all to complete", func() (withOutput[string], bool) {
		lines := process.logLines(`msg="`+indexupkeep.LineRebuild+`"`, "index=public.upkept_all", "outcome=completed")
		return readWith("no completed rebuild line yet", process.Output), len(lines) > 0
	})
	if rows, _ := upkeepPasses(t, database); rows == 0 {
		t.Errorf("duty_passes holds no row for the lease %s after the pass that started the rebuild", indexupkeep.Lease)
	}
}

// TestAServerWithNoGaugeSaysSoOnceAndStartsNoRebuild: a server whose named table's index is due
// but which names no gauge runs its passes, logs that it has no gauge once over several of them,
// and starts no rebuild.
func TestAServerWithNoGaugeSaysSoOnceAndStartsNoRebuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	upkeepTable(t, database, "ungauged")
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Binary: binary, Env: map[string]string{
		"DISPATCH_INDEX_UPKEEP_TABLES":        "public.ungauged",
		"DISPATCH_TEST_INDEX_UPKEEP_INTERVAL": "1s",
	}})
	process.waitHealthy(t)
	testwait.Until(t, "the no-gauge line", func() (withOutput[string], bool) {
		return readWith("no no-gauge line yet", process.Output), process.logged(`msg="` + indexupkeep.LineNoGauge + `"`)
	})
	first := testwait.Until(t, "a recorded pass of the index upkeep", func() (withOutput[time.Time], bool) {
		rows, latest := upkeepPasses(t, database)
		return readWith(latest, process.Output), rows > 0
	}).read
	seen := []time.Time{first}
	testwait.Until(t, "two more passes of the index upkeep after its no-gauge line", func() (withOutput[[]time.Time], bool) {
		if _, latest := upkeepPasses(t, database); !latest.Equal(seen[len(seen)-1]) {
			seen = append(seen, latest)
		}
		return readWith(seen, process.Output), len(seen) >= 3
	})
	if lines := process.logLines(`msg="` + indexupkeep.LineNoGauge + `"`); len(lines) != 1 {
		t.Errorf("the no-gauge line was logged %d times over three passes, want once:\n%s", len(lines), process.Output.String())
	}
	if lines := process.logLines(`msg="`+indexupkeep.LineStarted+`"`, "statement=rebuild"); len(lines) != 0 {
		t.Errorf("a server with no gauge started a rebuild: %q", lines)
	}
}

// TestAGiveWayBeforeBindIsLoggedThenRecordedAtBind: the server's store (openStore) holds R10's
// give-way, so a migration that a rebuild's backend holds up, one that holds UPKP and names itself
// dispatch-maintenance:reindex, cancels it and applies within its lock_timeout. A give-way heard
// before the boot binds its GiveWays to the store, as the migrations' are, is logged at once, with
// the waiting migration, and the record is not written; once bound, it is recorded as what held the
// rebuild's cycle, and logged no second time.
func TestAGiveWayBeforeBindIsLoggedThenRecordedAtBind(t *testing.T) {
	// Not parallel: a GiveWays logs to the process's default logger, which this test replaces.
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pid, held := heldByARebuild(t, ctx, database, "gw_boot")

	startup := &startupState{ctx: ctx, boot: resolveWith(t, hooks(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()}))}
	giving, err := startup.openStore()
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the boot's store to come back, so the pool closes", giving.Pool.Close)
	})
	const migration = "99991231235959_gw_boot_c.up.sql"
	set := migrationsWith(t, migration, `alter table public.gw_boot add column c int`)
	migrating, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	began := time.Now()
	if err := giving.MigrateSet(migrating, set); err != nil {
		t.Fatalf("the migration the holder held up answered %v after %v, want it applied: the boot's store gave no way", err, time.Since(began))
	}
	if took := time.Since(began); took > pgmigrate.LockTimeout {
		t.Errorf("the migration took %v, want it applied within its lock_timeout %v", took, pgmigrate.LockTimeout)
	}
	if err := testwait.Receive(t, "the holder's statement to end", held); err == nil || !strings.Contains(err.Error(), "57014") {
		t.Errorf("the holder's statement ended with %v, want its cancel, SQLSTATE 57014", err)
	}

	gave := strings.Split(strings.TrimSuffix(logs.Lines(`msg="`+indexupkeep.LineGaveWay+`"`), "\n"), "\n")
	if len(gave) != 1 || gave[0] == "" {
		t.Fatalf("logged %q, want one give-way line before the bind; the log:\n%s", gave, logs.String())
	}
	line := logAttributes(gave[0])
	if line["pid"] != strconv.FormatUint(uint64(pid), 10) || line["application"] != store.MaintenanceReindexApplication || line["to"] != migration || line["table"] != "" {
		t.Errorf("the give-way line before the bind = %s, want pid %d, application %s, to %s and no table yet", gave[0], pid, store.MaintenanceReindexApplication, migration)
	}
	if record := heldOf(t, database, "public.gw_boot"); record != nil {
		t.Errorf("the record holds %v before the bind, want nothing yet", record)
	}

	startup.giveWays.Bind(giving)
	record := heldOf(t, database, "public.gw_boot")
	if record["reason"] != "give_way" || record["pid"] != float64(pid) || record["statement"] != string(indexupkeep.StatementRebuild) || record["to"] != migration {
		t.Errorf("the record after the bind = %v, want the give-way of the rebuild's backend %d to %s", record, pid, migration)
	}
	if lines := strings.TrimSuffix(logs.Lines(`msg="`+indexupkeep.LineGaveWay+`"`), "\n"); strings.Count(lines, "\n") != 0 {
		t.Errorf("the bind logged the give-way again: %q", lines)
	}
}

// heldByARebuild creates public.<table>, records it in the index upkeep's record with a rebuild
// of public.<table>_all started on a session that holds UPKP and names itself
// dispatch-maintenance:reindex, as a rebuild's backend does, and has that session run a 60-second
// statement on the table, which a migration that alters it waits behind. It returns the session's
// pid and the channel its statement's end is sent on.
func heldByARebuild(t *testing.T, ctx context.Context, database *store.Store, table string) (uint32, <-chan error) {
	t.Helper()
	name := "public." + table
	for _, statement := range []string{`create table ` + name + ` (id int)`, `insert into ` + name + ` values (1)`,
		`insert into public.index_upkeep_tables (table_name, first_seen_option_off) values ('` + name + `', false)`} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = store.MaintenanceReindexApplication
	holder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	var pid uint32
	var backendStart time.Time
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1, 0)`, indexupkeep.KeyNamespace); err != nil {
		t.Fatalf("take UPKP as the rebuild's backend: %v", err)
	}
	if err := holder.QueryRow(ctx, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&pid, &backendStart); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into public.index_upkeep (index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del, baseline_at,
			rebuild_started_at, rebuild_backend, rebuild_backend_start)
		values ($1, $2, 0, 0, 0, 0, 0, now(), now(), $3, $4)`, name+"_all", name, int64(pid), backendStart); err != nil {
		t.Fatalf("record the holder as a rebuild's backend: %v", err)
	}
	held := make(chan error, 1)
	go func() {
		_, err := holder.Exec(ctx, `select pg_sleep(60) from `+name)
		held <- err
	}()
	testwait.Until(t, "the holder's statement to run on "+name, func() (string, bool) {
		var running bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1 and state = 'active')`, int64(pid)).Scan(&running)
		return "not running yet", err == nil && running
	})
	return pid, held
}

// migrationsWith is the store's migrations and one more, named name, that runs sql.
func migrationsWith(t *testing.T, name, sql string) fstest.MapFS {
	t.Helper()
	set := fstest.MapFS{"migrations/" + name: &fstest.MapFile{Data: []byte(sql)}}
	if err := fs.WalkDir(store.Migrations(), "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(store.Migrations(), path)
		set[path] = &fstest.MapFile{Data: data}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return set
}

// TestASubcommandsMigrationGivesWayAsTheBootsDoes: a DB subcommand opens and migrates its store
// (openMigratedWithoutBlockSchema, which openMigrated runs too) with the give-way of the boot's
// store (TestAGiveWayBeforeBindIsLoggedThenRecordedAtBind), so a migration the subcommand runs
// that a rebuild's backend holds up, one that holds UPKP and names itself
// dispatch-maintenance:reindex, cancels it and applies within its lock_timeout, and the give-way
// is recorded as what held the rebuild's cycle. A store opened without the give-way waits behind
// the backend instead, and fails this test.
func TestASubcommandsMigrationGivesWayAsTheBootsDoes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pid, held := heldByARebuild(t, ctx, database, "gw_sub")
	var out bytes.Buffer
	opened, ok := openMigratedWithoutBlockSchema(ctx, "backfill-files", database.Pool.Config().ConnString(), &out)
	if !ok {
		t.Fatalf("open the database as a DB subcommand does: %s", out.String())
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the subcommand's store to come back, so the pool closes", opened.Pool.Close)
	})
	const migration = "99991231235959_gw_sub_c.up.sql"
	migrating, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	began := time.Now()
	if err := opened.MigrateSet(migrating, migrationsWith(t, migration, `alter table public.gw_sub add column c int`)); err != nil {
		t.Fatalf("the migration the holder held up answered %v after %v, want it applied: the subcommand's store gave no way", err, time.Since(began))
	}
	if took := time.Since(began); took > pgmigrate.LockTimeout {
		t.Errorf("the migration took %v, want it applied within its lock_timeout %v", took, pgmigrate.LockTimeout)
	}
	if err := testwait.Receive(t, "the holder's statement to end", held); err == nil || !strings.Contains(err.Error(), "57014") {
		t.Errorf("the holder's statement ended with %v, want its cancel, SQLSTATE 57014", err)
	}
	record := heldOf(t, database, "public.gw_sub")
	if record["reason"] != "give_way" || record["pid"] != float64(pid) || record["statement"] != string(indexupkeep.StatementRebuild) || record["to"] != migration {
		t.Errorf("the record = %v, want the give-way of the rebuild's backend %d to %s", record, pid, migration)
	}
}

// TestTheMigrateStepAndAStepOnBootGiveWayAsTheBootDoes: envoy-dispatch migrate opens its store
// (openReleaseStore, which migrateRelease runs) and a step-on boot opens its own
// (startupState.openStepStore, which openDatabase runs) with the give-way of the step-off boot's
// store (TestAGiveWayBeforeBindIsLoggedThenRecordedAtBind), so a migration on either that a
// rebuild's backend holds up, one that holds UPKP and names itself dispatch-maintenance:reindex,
// cancels it and applies within its lock_timeout, and once bound the give-way is recorded as what
// held the rebuild's cycle. A store opened without the give-way waits behind the backend instead,
// and fails this test.
func TestTheMigrateStepAndAStepOnBootGiveWayAsTheBootDoes(t *testing.T) {
	t.Parallel()
	for _, opener := range []struct {
		name, table string
		open        func(t *testing.T, ctx context.Context, databaseURL string) (*store.Store, *indexupkeep.GiveWays)
	}{
		{"envoy-dispatch migrate's store", "gw_migrate", func(t *testing.T, ctx context.Context, databaseURL string) (*store.Store, *indexupkeep.GiveWays) {
			var giveWays indexupkeep.GiveWays
			opened, err := openReleaseStore(ctx, databaseURL, &giveWays)
			if err != nil {
				t.Fatalf("openReleaseStore: %v", err)
			}
			return opened, &giveWays
		}},
		{"a step-on boot's store", "gw_step", func(t *testing.T, ctx context.Context, databaseURL string) (*store.Store, *indexupkeep.GiveWays) {
			startup := &startupState{ctx: ctx, boot: resolveWith(t, hooks(map[string]string{"DATABASE_URL": databaseURL}))}
			opened := startup.openStepStore()
			if opened == nil {
				t.Fatal("openStepStore opened no store before the test's context ended")
			}
			return opened, &startup.giveWays
		}},
	} {
		t.Run(opener.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			pid, held := heldByARebuild(t, ctx, database, opener.table)
			opened, giveWays := opener.open(t, ctx, database.Pool.Config().ConnString())
			t.Cleanup(func() {
				testwait.Returns(t, "every connection of "+opener.name+" to come back, so the pool closes", opened.Pool.Close)
			})
			migration := "99991231235959_" + opener.table + "_c.up.sql"
			migrating, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			began := time.Now()
			if err := opened.MigrateSet(migrating, migrationsWith(t, migration, `alter table public.`+opener.table+` add column c int`)); err != nil {
				t.Fatalf("the migration the holder held up answered %v after %v, want it applied: %s gave no way", err, time.Since(began), opener.name)
			}
			if took := time.Since(began); took > pgmigrate.LockTimeout {
				t.Errorf("the migration took %v, want it applied within its lock_timeout %v", took, pgmigrate.LockTimeout)
			}
			if err := testwait.Receive(t, "the holder's statement to end", held); err == nil || !strings.Contains(err.Error(), "57014") {
				t.Errorf("the holder's statement ended with %v, want its cancel, SQLSTATE 57014", err)
			}
			giveWays.Bind(opened)
			record := heldOf(t, database, "public."+opener.table)
			if record["reason"] != "give_way" || record["pid"] != float64(pid) || record["statement"] != string(indexupkeep.StatementRebuild) || record["to"] != migration {
				t.Errorf("the record = %v, want the give-way of the rebuild's backend %d to %s", record, pid, migration)
			}
		})
	}
}

// heldOf is table's held in the index upkeep's record, nil where it holds none.
func heldOf(t *testing.T, database *store.Store, table string) map[string]any {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `select held from public.index_upkeep_tables where table_name = $1`, table).Scan(&raw); err != nil {
		t.Fatalf("read %s's held: %v", table, err)
	}
	if raw == nil {
		return nil
	}
	var held map[string]any
	if err := json.Unmarshal(raw, &held); err != nil {
		t.Fatalf("read %s's held %s: %v", table, raw, err)
	}
	return held
}
