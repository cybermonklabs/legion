package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func removeMiddleMigration(t *testing.T, db *store.Store) string {
	t.Helper()
	versions, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	middle := versions[len(versions)/2]
	migrateSQL(t, db, `delete from schema_migrations where version = $1`, middle.Version)
	return "migration " + strings.TrimSuffix(middle.Name, ".up.sql")
}

func holdServingRegistry(t *testing.T, db *store.Store) func() {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := processes.LockRegistry(ctx, tx); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAStepOnServerJoinsTheRegistryOnlyAfterThePrerequisitesPass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	row := undoneReleasePass[readiness.PassDecisionsPhase1]
	migrateSQL(t, db, row.change)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, row.missing)
	requireStartingRoutes(t, p)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Fatalf("processes registered before prerequisites: %d", n)
	}
	releaseResult(t, env, 0, "", "migrate")
	waitReadyz(t, p)
	requireServedAsset(t, p)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 1 {
		t.Fatalf("processes registered after readiness: %d, want 1", n)
	}
}

// The lines a step-on server writes, on its boot goroutine, when its readiness gate opens and when
// it starts the event store's ClickHouse migrations.
const (
	gateOpenedLine      = `msg="dispatch: readiness gate opened"`
	eventStoreStartLine = `msg="dispatch: starting the event store migrations"`
)

// With ClickHouse configured and refusing every request, migrate applies this build's Postgres
// migrations and sends ClickHouse nothing, and a step-on server becomes ready and stays ready: no
// ClickHouse fact is a readiness prerequisite. The server starts the event store's migrations
// (telemetry.Run) once, and only after its readiness gate has opened: while a release pass is
// undone ClickHouse receives no request, and the start line follows the gate's in the log.
func TestAClickHouseOutageHoldsNeitherMigrateNorReadiness(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	clickHouse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "the ClickHouse stand-in refuses every request", http.StatusServiceUnavailable)
	}))
	t.Cleanup(clickHouse.Close)
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	env["DISPATCH_CLICKHOUSE_URL"] = clickHouse.URL
	env["DISPATCH_CLICKHOUSE_SCHEMA_USER"] = "legion_schema"
	releaseResult(t, env, 0, "", "migrate")
	if n := requests.Load(); n != 0 {
		t.Fatalf("migrate sent ClickHouse %d requests, want none", n)
	}
	row := undoneReleasePass[readiness.PassDecisionsPhase1]
	migrateSQL(t, db, row.change)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, row.missing)
	if n := requests.Load(); n != 0 {
		t.Fatalf("ClickHouse received %d requests from a server whose gate is shut, want none", n)
	}
	releaseResult(t, env, 0, "", "migrate")
	waitReadyz(t, p)
	p.WaitForOutput(t, eventStoreStartLine)
	testwait.Until(t, "ClickHouse to receive the event store's first request", func() (int64, bool) {
		n := requests.Load()
		return n, n > 0
	})
	requireReadyz(t, p.url(""), time.Second)
	out := p.Output.String()
	if gate, start := strings.Index(out, gateOpenedLine), strings.Index(out, eventStoreStartLine); gate < 0 || start < gate {
		t.Errorf("the event store migrations started at byte %d of the log and the readiness gate opened at byte %d; want the start after the gate", start, gate)
	}
	if n := strings.Count(out, eventStoreStartLine); n != 1 {
		t.Errorf("the event store migrations started %d times, want once", n)
	}
}

// A step-on server runs the parent status repair once its readiness gate has opened, beside the
// boot repairs: until the last process of the earlier list stops, it can close a newly listed
// issue over an open one after migrate's repair, and the next start repairs it. Over a database
// where REL-1 was closed over the open REL-2 after migrate recorded its receipt, the server is
// ready on that receipt, then reopens REL-1 as Dispatch's system actor, and the repair's line
// follows the gate's in the log.
func TestAStepOnProcessRepairsTheParentStatusesOnceReady(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	listRepairProject(t, db, env)
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, db, repairPlant)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	// The process logs the repair's end with its counts whether or not it reopened REL-1, so the
	// row waits a minute for that whole line and then judges the counts, rather than waiting out
	// the binary's deadline for one count it may never log.
	const finished = `msg="dispatch: parent status repair finished"`
	testwait.Eventually(t, "Dispatch to log the end of its parent status repair once ready", func() bool {
		out := p.Output.String()
		at := strings.Index(out, finished)
		return at >= 0 && strings.Contains(out[at:], "\n")
	})
	const repaired = finished + ` reopened=1 failed=0`
	if out := p.Output.String(); !strings.Contains(out, repaired) {
		t.Fatalf("Dispatch did not log %q:\n%s", repaired, out)
	}
	requireReleaseIssues(t, db, map[string]string{"REL-1": "in_progress -", "REL-2": "todo REL-1"})
	requireRepairBootComments(t, db, "REL-1")
	out := p.Output.String()
	if gate, at := strings.Index(out, gateOpenedLine), strings.Index(out, repaired); gate < 0 || at < gate {
		t.Errorf("the parent status repair finished at byte %d of the log and the readiness gate opened at byte %d; want the repair after the gate", at, gate)
	}
}

// A step-on server starts the task that makes the meaning vector partitions and builds their HNSW
// indexes, which is DDL, once, and only after its readiness gate has opened. Over a database whose
// meaning vector fill is done and one of whose projects has no partition, the task's start line and
// its build of that partition's index both follow the gate's line in the log.
func TestAStepOnProcessStartsTheMeaningVectorIndexBuildOnceReady(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, db, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	migrateSQL(t, db, `insert into projects (key, name, default_assignee) values ('MVIB', 'Meaning vector index build', 'alice@d.example')`)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	started := `msg="` + meaningVectorIndexBuildStartLine + `"`
	const built = `msg="dispatch: building a meaning vector index"`
	p.WaitForOutput(t, started, built)
	out := p.Output.String()
	gate := strings.Index(out, gateOpenedLine)
	for _, line := range []string{started, built} {
		if at := strings.Index(out, line); gate < 0 || at < gate {
			t.Errorf("%s is at byte %d of the log and the readiness gate opened at byte %d; want it after the gate", line, at, gate)
		}
	}
	if n := strings.Count(out, started); n != 1 {
		t.Errorf("the meaning vector index build started %d times, want once", n)
	}
}

// A step-on server starts the index upkeep, whose rebuilds, changes of a table's
// vacuum_index_cleanup and drops of leftovers are DDL, once, and only after its readiness gate has
// opened. Over a database holding a named table whose HNSW index is due at once, beside a gauge
// every guard of a rebuild admits, the upkeep's start line and the start of its first statement
// both follow the gate's line in the log. A server that started the upkeep with its store loops
// logs the start line before the gate's, since the gate opens in serve, after those loops.
func TestAStepOnProcessStartsTheIndexUpkeepOnceReady(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	upkeepTable(t, db, "step_upkept")
	env["DISPATCH_INDEX_UPKEEP_TABLES"] = "public.step_upkept"
	env["DISPATCH_INDEX_UPKEEP_BUILD_MEMORY"] = "64MB"
	env["DISPATCH_TEST_DATABASE_GAUGE_FILE"] = writeFile(t, "gauge.json", upkeepGauge)
	env["DISPATCH_TEST_INDEX_UPKEEP_INTERVAL"] = "1s"
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	started := `msg="` + indexUpkeepStartLine + `"`
	statement := `msg="` + indexupkeep.LineStarted + `"`
	p.WaitForOutput(t, started, statement)
	out := p.Output.String()
	gate := strings.Index(out, gateOpenedLine)
	for _, line := range []string{started, statement} {
		if at := strings.Index(out, line); gate < 0 || at < gate {
			t.Errorf("%s is at byte %d of the log and the readiness gate opened at byte %d; want it after the gate", line, at, gate)
		}
	}
	if n := strings.Count(out, started); n != 1 {
		t.Errorf("the index upkeep started %d times, want once", n)
	}
}

// A step-on server starts its announcer only after its readiness gate has opened, since the
// announcer's pass makes the delivery rank cutover (api.DeliveryRankCutover), an ALTER of
// project_rank_orders. The server is a stamped build serving as the only live process, so its
// announcer's first pass finds the fleet agreeing on its own build and makes the cutover at once.
// The announcer's start line and the cutover's own line follow the gate's line, the start once,
// and where the test login may create an event trigger, the ALTER is recorded no earlier than the
// gate's line.
func TestAStepOnProcessStartsItsAnnouncerOnceReady(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	// A stamped build: the announcer names no fleet build for an unstamped one, so it would make no
	// cutover.
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-decisions-b", "decisions-build-b", serverTag)
	releaseProcessExit(t, startForReleaseBuild(t, binary, env, "migrate"), 0)
	timed := timeDDLCommands(t, db)
	p := startDispatchProcessWith(t, env["DATABASE_URL"], dispatchOptions{Binary: binary, Env: env, WebDist: env["DISPATCH_WEB_DIST"]})
	waitReadyz(t, p)
	started := `msg="` + announcerStartLine + `"`
	const made = `msg="dispatch: made the delivery rank cutover: one board order across projects"`
	p.WaitForOutput(t, started, made)
	out := p.Output.String()
	gate := strings.Index(out, gateOpenedLine)
	for _, line := range []string{started, made} {
		if at := strings.Index(out, line); gate < 0 || at < gate {
			t.Errorf("%s is at byte %d of the log and the readiness gate opened at byte %d; want it after the gate", line, at, gate)
		}
	}
	if n := strings.Count(out, started); n != 1 {
		t.Errorf("the announcer started %d times, want once", n)
	}
	if !timed {
		return
	}
	const ofRankOrders = `from public.timed_ddl_commands
		where tag = 'ALTER TABLE' and object = 'public.project_rank_orders'`
	testwait.Until(t, "the delivery rank cutover's ALTER of project_rank_orders", func() (bool, bool) {
		altered := migrateRead[bool](t, db, `select exists (select `+ofRankOrders+`)`)
		return altered, altered
	})
	// slog writes the gate's time truncated to the millisecond, so an ALTER after the gate is
	// recorded at that time or later.
	altered := migrateRead[time.Time](t, db, `select min(at) `+ofRankOrders)
	if opened := p.loggedAt(t, gateOpenedLine); altered.Before(opened) {
		t.Errorf("project_rank_orders was altered at %s, before the readiness gate opened at %s", altered.Format(time.RFC3339Nano), opened.Format(time.RFC3339Nano))
	}
}

// timeDDLCommands records each DDL command's tag, object and time, as each ends, and answers
// whether it could: an event trigger needs a superuser.
func timeDDLCommands(t *testing.T, db *store.Store) bool {
	t.Helper()
	if !migrateRead[bool](t, db, `select current_setting('is_superuser') = 'on'`) {
		t.Log("DDL event trigger omitted: test login is not a superuser; checking the start line alone")
		return false
	}
	migrateSQL(t, db, `
		create table public.timed_ddl_commands (tag text not null, object text, at timestamptz not null);
		create function public.time_ddl_command() returns event_trigger language plpgsql as $$
		begin
			insert into public.timed_ddl_commands
			select command_tag, object_identity, clock_timestamp() from pg_event_trigger_ddl_commands();
		end $$;
		create event trigger time_ddl_command on ddl_command_end execute function public.time_ddl_command();`)
	return true
}

var releaseWriteTables = []string{
	"schema_migrations", "release_pass_receipts", "document_search_backfill", "session_titles_backfill",
	"issue_sessions_fill", "dashboard_builds", "dashboard_assets", "dashboard_build_assets",
}

// installDDLWitness counts attempted DDL, even if the statement or transaction rolls back:
// PostgreSQL sequences are not transactional. The catalog witness also runs on non-superusers.
func installDDLWitness(t *testing.T, db *store.Store) func() {
	t.Helper()
	if !migrateRead[bool](t, db, `select current_setting('is_superuser') = 'on'`) {
		t.Log("DDL event trigger omitted: test login is not a superuser; checking the public catalog and row counters")
		return func() {}
	}
	migrateSQL(t, db, `
		create sequence public.boot_ddl_witness;
		create table public.boot_ddl_commands (tag text not null);
		create function public.witness_boot_ddl() returns event_trigger language plpgsql as $$
		begin
			perform nextval('public.boot_ddl_witness');
			insert into public.boot_ddl_commands values (tg_tag);
		end $$;
		create event trigger witness_boot_ddl on ddl_command_start execute function public.witness_boot_ddl();`)
	t.Log("DDL event trigger installed")
	return func() {
		t.Helper()
		if migrateRead[bool](t, db, `select is_called or exists (select from public.boot_ddl_commands) from public.boot_ddl_witness`) {
			t.Error("the DDL event trigger recorded a command")
		}
	}
}

func publicCatalog(t *testing.T, db *store.Store) []string {
	t.Helper()
	return migrateRead[[]string](t, db, `
		with rel as (select c.* from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'),
		rows as (
			select format('relation %s %s %s %s', relname, relkind, reltype, relfilenode) from rel
			union all
			select format('column %s %s %s %s %s %s %s %s', r.relname, a.attnum, a.attname, a.atttypid,
			              a.atttypmod, a.attnotnull, a.attidentity, pg_get_expr(d.adbin, d.adrelid))
			from pg_attribute a join rel r on r.oid = a.attrelid left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attnum > 0
			union all
			select format('index %s', pg_get_indexdef(i.indexrelid)) from pg_index i join rel r on r.oid = i.indrelid
			union all
			select format('constraint %s %s %s', r.relname, c.conname, pg_get_constraintdef(c.oid)) from pg_constraint c join rel r on r.oid = c.conrelid
			union all
			select format('trigger %s %s', tg.tgenabled, pg_get_triggerdef(tg.oid)) from pg_trigger tg join rel r on r.oid = tg.tgrelid
		)
		select array_agg(format order by format) from rows`)
}

func postgresTableStats(t *testing.T, db *store.Store, expr string, tables []string) map[string]int64 {
	t.Helper()
	return migrateRead[map[string]int64](t, db, `select coalesce(jsonb_object_agg(relname, `+expr+`), '{}')
		from pg_stat_user_tables where schemaname = 'public' and ($1::text[] is null or relname = any($1))`, tables)
}

func waitForPostgresStats(t *testing.T) {
	t.Helper()
	// The test's own connection cannot flush a different backend. Wait the idle flush window
	// before reading cumulative counters, not a snapshot taken while the writes are pending.
	testwait.Receive(t, "idle Postgres statistics to flush", time.After(10*time.Second))
}

func assertTableStatsUnchanged(t *testing.T, before, after map[string]int64) {
	t.Helper()
	for table, n := range before {
		if got, ok := after[table]; !ok || got != n {
			t.Errorf("%s counter: before %d, after %d (present=%t)", table, n, got, ok)
		}
	}
	for table := range after {
		if _, ok := before[table]; !ok {
			t.Errorf("unexpected table in stats: %s", table)
		}
	}
}

type releaseWrites struct {
	catalog    []string
	tableStats map[string]int64
	rows       map[string]string
}

func readReleaseWrites(t *testing.T, db *store.Store, allTables bool) releaseWrites {
	t.Helper()
	rows := make(map[string]string)
	for _, table := range releaseWriteTables {
		row := `to_jsonb(t)`
		if !allTables && table == "dashboard_builds" {
			// A process that reaches readiness may stamp these two fields when it registers.
			row += ` - 'first_started_at' - 'last_started_at'`
		}
		rows[table] = migrateRead[string](t, db, `select coalesce(jsonb_agg(`+row+` order by to_jsonb(t))::text, '[]') from `+table+` t`)
	}
	var tables []string
	if !allTables {
		tables = releaseWriteTables
	}
	return releaseWrites{publicCatalog(t, db), postgresTableStats(t, db, `n_tup_ins + n_tup_upd + n_tup_del`, tables), rows}
}

func assertReleaseWritesUnchanged(t *testing.T, before, after releaseWrites) {
	t.Helper()
	if !slices.Equal(before.catalog, after.catalog) {
		t.Error("public database catalog changed")
	}
	assertTableStatsUnchanged(t, before.tableStats, after.tableStats)
	for table, want := range before.rows {
		if got := after.rows[table]; got != want {
			t.Errorf("%s rows changed: before %s, after %s", table, want, got)
		}
	}
}

//nolint:paralleltest // it holds a ten-second quiet window in which the waiting process must write nothing, then holds /readyz to requireReadyz's one second; load could slow its readiness polls so fewer of them fall inside the window, or break that bound.
func TestAStepOnServerWritesNothingOverADatabaseMissingAMigration(t *testing.T) {
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	listRepairProject(t, db, env)
	releaseResult(t, env, 0, "", "migrate")
	missing := removeMiddleMigration(t, db)
	assertNoDDL := installDDLWitness(t, db)
	migrateSQL(t, db, `select pg_stat_force_next_flush()`)
	before := readReleaseWrites(t, db, true)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, missing)
	testwait.Receive(t, "the missing migration to hold readiness for ten seconds", time.After(10*time.Second))
	requireReadyz(t, p.url(""), time.Second, missing)
	p.Terminate(t)
	releaseProcessExit(t, p.Process, 0) // Exiting closes the backend and flushes its counters.
	assertReleaseWritesUnchanged(t, before, readReleaseWrites(t, db, true))
	assertNoDDL()
	if got := migrateRead[int](t, db, `select count(*) from server_processes`); got != 0 {
		t.Errorf("server processes = %d, want none", got)
	}
}

//nolint:paralleltest // it orders its counter read behind a ten-second sleep for the Dispatch backends' idle statistics flush (waitForPostgresStats), which load could delay past the read, and holds /readyz to requireReadyz's one second.
func TestAStepOnServerRunsNoReleaseWorkAfterItIsReady(t *testing.T) {
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	listRepairProject(t, db, env)
	// The display tree fill starts once the process is ready, and its retention drops the partitions
	// of versions it no longer keeps (here the empty legacy partition): DDL after readiness, which is
	// no release work. TestAStepOnProcessStartsTheDisplayTreeFillOnceReady holds it to after the gate.
	env["DISPATCH_TEXT_TREE_FILL"] = "off"
	releaseResult(t, env, 0, "", "migrate")
	// The repair's project REL has no meaning-vector partition: a project acquires one in the
	// background (api.RunMeaningVectorIndexBuild), which a step-on server starts only once it is
	// ready, and its partition and graph are DDL after readiness, no release work. Make both now.
	ctx := testwait.Context(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make every project's meaning-vector partition: %v", err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build every partition's graph: %v", err)
	}
	assertNoDDL := installDDLWitness(t, db)
	before := readReleaseWrites(t, db, false)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	instance := migrateRead[string](t, db, `select instance::text from server_processes`)
	waitForPostgresStats(t)
	requireReadyz(t, p.url(""), time.Second)
	// Allow exactly one build-row update, the registration's serving start stamp.
	before.tableStats["dashboard_builds"]++
	assertReleaseWritesUnchanged(t, before, readReleaseWrites(t, db, false))
	assertNoDDL()
	if got := migrateRead[[]string](t, db, `select array_agg(instance::text) from server_processes`); len(got) != 1 || got[0] != instance {
		t.Errorf("server processes = %v, want only the registered instance %s", got, instance)
	}
}

// A step-on server starts no deferred index build, not even one with nothing left to build:
// `migrate` built the optional indexes before its readiness gate opened, and the build runs the
// migration runner, whose lock the next release's migrate step takes. The shutdown waits for a
// started build, so its line is in the output once the process has exited.
func TestAStepOnServerStartsNoDeferredIndexBuild(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	p.Terminate(t)
	releaseProcessExit(t, p.Process, 0)
	if out := p.Output.String(); strings.Contains(out, deferredIndexBuildLine) {
		t.Fatalf("the step-on server started the deferred index build (%q):\n%s", deferredIndexBuildLine, out)
	}
}

func TestAStepOnServerWritesNoAssetBytes(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, db, `
		create sequence asset_write_attempts;
		create function witness_asset_write() returns trigger language plpgsql as $$
		begin
			perform nextval('asset_write_attempts');
			return null;
		end $$;
		create trigger witness_asset_write before insert or update or delete on dashboard_assets
			for each statement execute function witness_asset_write();
		create trigger witness_link_write before insert or update or delete on dashboard_build_assets
			for each statement execute function witness_asset_write();`)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	requireServedAsset(t, p)
	p.Terminate(t)
	releaseProcessExit(t, p.Process, 0)
	if migrateRead[bool](t, db, `select is_called from asset_write_attempts`) {
		t.Fatal("the serving process ran an asset or asset-link write statement")
	}
}

//nolint:paralleltest // its migrate wait --timeout releaseTestTimeout must exit 0 within those 1500 ms, and /readyz must answer within requireReadyz's one second: wall-clock bounds load could make a correct product miss.
func TestAStepOffServerMigratesFillsAndPublishesBeforeItListens(t *testing.T) {
	for _, mode := range []string{"unset", "off"} {
		t.Run(mode, func(t *testing.T) {
			db := storetest.Open(t)
			env := stepEnvironment(t, db)
			if mode == "unset" {
				delete(env, "DISPATCH_MIGRATE_STEP")
			} else {
				env["DISPATCH_MIGRATE_STEP"] = mode
			}
			seedReleaseFill(t, db, 1)
			migrateSQL(t, db, `drop table release_pass_receipts;
				delete from schema_migrations where version = 20261222175000;`)
			p := stepProcess(t, db, env)
			p.WaitForOutput(t, p.listeningLine())
			requireReadyz(t, p.url(""), time.Second)
			requireServedAsset(t, p)
			releaseResult(t, env, 0, "", "migrate", "wait", "--timeout", releaseTestTimeout)
			migrateEmbeddedVersions(t, db)
			output := p.Output.String()
			listening := strings.Index(output, p.listeningLine())
			for _, line := range []string{
				`msg="dispatch: filled document_search for the documents stored before this release"`,
				`msg="dispatch: filled session_titles for the events stored before this release"`,
				`msg="dispatch: filled issue_sessions"`,
				`msg="dispatch: published dashboard assets"`,
			} {
				if at := strings.Index(output, line); at < 0 || at >= listening {
					t.Errorf("%s did not precede listening:\n%s", line, output)
				}
			}
		})
	}
	// A step-off server serves before it builds the optional indexes (store.MigrateDeferredIndexes),
	// so its /readyz names an optional index's migration until that build records it.
	t.Run("optional index pending", func(t *testing.T) {
		ctx := testwait.Context(t)
		db := storetest.Open(t)
		env := stepEnvironment(t, db)
		delete(env, "DISPATCH_MIGRATE_STEP")
		migrateSQL(t, db, `drop index legion_current_tree_above;
			delete from schema_migrations where version = 20261221211037;`)
		// A concurrent index build waits for every older snapshot, so this one holds the build.
		holder, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Close(context.Background())
		snapshot, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = snapshot.Rollback(context.Background()) }()
		if _, err := snapshot.Exec(ctx, `select pg_current_snapshot()`); err != nil {
			t.Fatal(err)
		}
		p := stepProcess(t, db, env)
		p.WaitForOutput(t, p.listeningLine())
		testwait.Eventually(t, "the optional index's build waiting for the older snapshot", func() bool {
			return migrateRead[bool](t, db, `select exists (select from pg_stat_progress_create_index
				where datname = current_database() and relid = 'legion_current'::regclass
				and phase = 'waiting for old snapshots' and current_locker_pid = $1)`, holder.PgConn().PID())
		})
		pending := []string{"migration 20261221211037_legion_current_tree_above"}
		testwait.Eventually(t, "/readyz to name the pending optional index", func() bool {
			return readReadyz(t, p.url(""), 2*time.Second).matches(pending)
		})
		if err := snapshot.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		waitReadyz(t, p)
	})
}

func TestTheDecisionsPassRecordsItsEndWhenNothingIsOwed(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	build, err := hashReleaseExecutable(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name     string
		hold     bool
		receipts []string
	}{
		{"normal", false, []string{build}}, {"held", true, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := storetest.Open(t)
			env := stepEnvironment(t, db)
			if row.hold {
				env["DISPATCH_TEST_HOOKS"], env["DISPATCH_TEST_HOLD_DECISIONS_STEP"] = "1", "1"
			}
			if n := migrateRead[int](t, db, `select count(*) from asks`); n != 0 {
				t.Fatalf("test database has %d asks", n)
			}
			releaseResult(t, env, 0, "", "migrate")
			requireDecisionsReceipts(t, db, row.receipts...)
		})
	}
}

func requireDecisionsReceipts(t *testing.T, db *store.Store, builds ...string) {
	t.Helper()
	got := migrateRead[[]string](t, db, `select coalesce(array_agg(build order by build), '{}')
		from release_pass_receipts where pass = $1`, readiness.PassDecisionsPhase1)
	slices.Sort(builds)
	if !slices.Equal(got, builds) {
		t.Fatalf("decisions receipts = %v, want %v", got, builds)
	}
}

//nolint:paralleltest // build B's migrate wait --timeout 45s must outlast B's wait for a process slot (dispatchSlots.take), which other tests' processes would lengthen, B's boot and B's migrate step: a wall-clock bound load could make a correct product miss.
func TestADecisionsRecordOfAnotherBuildReleasesNoWait(t *testing.T) {
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	a := cmdtest.Build(t, "envoy-dispatch", serverTag)
	// A non-commit stamp changes the binary but leaves releaseBuild on the executable-hash path.
	b := cmdtest.BuildStamped(t, "envoy-dispatch-decisions-b", "decisions-build-b", serverTag)
	aID, err := hashReleaseExecutable(a)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := hashReleaseExecutable(b)
	if err != nil || aID == bID {
		t.Fatalf("build IDs: A %q, B %q (%v), want different executable hashes", aID, bID, err)
	}
	releaseResult(t, env, 0, aID, "migrate")
	requireDecisionsReceipts(t, db, aID)
	// Only the decisions receipt tells A from B: B's version-counts fill has nothing to fill after A's.
	if err := readiness.RecordPassReceipt(testwait.Context(t), db.Pool, readiness.PassVersionCountsFill, bID); err != nil {
		t.Fatal(err)
	}

	unlock := holdServingRegistry(t, db)
	const waiterName = "decisions-build-b-waiter"
	waitEnv := map[string]string{
		"DATABASE_URL":      releaseDSN(t, env["DATABASE_URL"], "application_name", waiterName),
		"DISPATCH_WEB_DIST": env["DISPATCH_WEB_DIST"],
	}
	wait := startForReleaseBuild(t, b, waitEnv, "migrate", "wait", "--timeout", "45s")
	testwait.Eventually(t, "build B's waiter to read its prerequisites", func() bool {
		select {
		case <-wait.Exited:
			t.Fatalf("build B's waiter exited before its receipt:\n%s", wait.Output)
		default:
		}
		return migrateRead[bool](t, db, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and application_name = $1 and query = 'rollback')`, waiterName)
	})
	p := startDispatchProcessWith(t, env["DATABASE_URL"], dispatchOptions{Binary: b, Env: env, WebDist: env["DISPATCH_WEB_DIST"]})
	waitReadyz(t, p, "pass decisions-phase-1")
	select {
	case <-wait.Exited:
		t.Fatalf("build B's waiter exited using A's receipt:\n%s", wait.Output)
	default:
	}

	// An older build can create an ask in the same instant B's receipt becomes visible.
	// The held registry keeps B's catch-up tick from marking that row while both readers run.
	migrateSQL(t, db, migrateProject+`
		create function leave_old_ask() returns trigger language plpgsql as $$
		begin
			insert into asks (issue_key, author, question) values ('REL-1', '{"kind":"user","id":"operator@example.com"}', 'Still owed?');
			return new;
		end $$;
		create trigger leave_old_ask after insert on release_pass_receipts for each row
			when (new.pass = 'decisions-phase-1') execute function leave_old_ask();`)
	// Publication commits before prune tries to take the held registry lock. Check the receipt
	// and readiness while prune waits, then wait for migrate to exit after releasing the lock.
	step := startForReleaseBuild(t, b, env, "migrate")
	releaseProcessExit(t, wait, 0)
	requireDecisionsReceipts(t, db, aID, bID)
	waitReadyz(t, p, "registry")
	if n := migrateRead[int](t, db, `select count(*) from asks where node_kind is null`); n != 1 {
		t.Fatalf("unmarked legacy asks before the gate opens = %d, want one", n)
	}
	unlock()
	releaseProcessExit(t, step, 0)
	waitReadyz(t, p)
	requireServedAsset(t, p)
	requireReadyz(t, p.url(""), time.Second)
}

func startForReleaseBuild(t *testing.T, binary string, env map[string]string, args ...string) *cmdtest.Process {
	t.Helper()
	cmd := releaseCommand(t, env, args...)
	cmd.Path, cmd.Args[0] = binary, binary
	return cmdtest.Start(t, strings.Join(args, " "), cmd)
}
