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
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
	if err := storetest.LetSitIdle(ctx, tx); err != nil {
		t.Fatal(err)
	}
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
	metrics := string(p.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
	for _, outcome := range []string{"written", "dropped", "failed", "abandoned"} {
		sample := accesslog.LinesMetric + `{outcome="` + outcome + `"} 0`
		if !strings.Contains(metrics, sample+"\n") {
			t.Errorf("the first scrape while prerequisites are missing has no zero sample %s:\n%s", sample, metrics)
		}
	}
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

const (
	gateOpenedMessage   = "dispatch: readiness gate opened"
	gateOpenedLine      = `msg="` + gateOpenedMessage + `"`
	eventStoreStartLine = `msg="dispatch: starting the event store migrations"`
)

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

func TestAStepOnProcessRepairsTheParentStatusesOnceReady(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	listRepairProject(t, db, env)
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, db, repairPlant)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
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

func TestAStepOnProcessStartsItsAnnouncerOnceReady(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-decisions-b", "decisions-build-b", serverTag)
	releaseProcessExit(t, startForReleaseBuild(t, binary, env, "migrate"), 0)
	timed := timeDDLCommands(t, db)
	p := startDispatchProcessWith(t, env["DATABASE_URL"], dispatchOptions{Binary: binary, Env: env, WebDist: env["DISPATCH_WEB_DIST"]})
	waitReadyz(t, p)
	started := logLine(announcerStartLine)
	made := logLine("dispatch: made the delivery rank cutover: one board order across projects")
	p.awaitLoggedLine(t, started)
	p.awaitLoggedLine(t, made)
	gate := p.logIndex(logLine(gateOpenedMessage))
	for _, want := range []lineWant{started, made} {
		if at := p.logIndex(want); gate < 0 || at < gate {
			t.Errorf("a line of %s is line %d of the log and the readiness gate opened at line %d; want it after the gate", want, at, gate)
		}
	}
	if n := len(p.linesMatching(started)); n != 1 {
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
	altered := migrateRead[time.Time](t, db, `select min(at) `+ofRankOrders)
	if opened := p.loggedLineAt(t, logLine(gateOpenedMessage)); altered.Before(opened) {
		t.Errorf("project_rank_orders was altered at %s, before the readiness gate opened at %s", altered.Format(time.RFC3339Nano), opened.Format(time.RFC3339Nano))
	}
}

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
	"schema_migrations", "release_pass_receipts", "dashboard_builds", "dashboard_assets", "dashboard_build_assets",
}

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

func nameServerConnections(t *testing.T, env map[string]string) {
	t.Helper()
	env["DATABASE_URL"] = releaseDSN(t, env["DATABASE_URL"], "application_name", "server-under-test")
}

func endServerConnectionsToReportStats(t *testing.T, db *store.Store) {
	t.Helper()
	ended := migrateRead[[]int32](t, db, `select coalesce(array_agg(pid) filter (where pg_terminate_backend(pid)), '{}')
		from pg_stat_activity where datname = current_database() and application_name <> ''`)
	if len(ended) == 0 {
		t.Fatal("no named connection of the server to end, so nothing reports what it read and wrote")
	}
	testwait.Eventually(t, "each ended connection to report its statistics and go", func() bool {
		return migrateRead[int](t, db, `select count(*) from pg_stat_activity where pid = any($1)`, ended) == 0
	})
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
	releaseProcessExit(t, p.Process, 0)
	assertReleaseWritesUnchanged(t, before, readReleaseWrites(t, db, true))
	assertNoDDL()
	if got := migrateRead[int](t, db, `select count(*) from server_processes`); got != 0 {
		t.Errorf("server processes = %d, want none", got)
	}
}

//nolint:paralleltest // it holds a ten-second window in which the ready server must do no release work, then holds /readyz to requireReadyz's one second; load could slow the server's loops so fewer of them run inside the window, or break that bound.
func TestAStepOnServerRunsNoReleaseWorkAfterItIsReady(t *testing.T) {
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	listRepairProject(t, db, env)
	env["DISPATCH_TEXT_TREE_FILL"] = "off"
	releaseResult(t, env, 0, "", "migrate")
	ctx := testwait.Context(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make every project's meaning-vector partition: %v", err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatalf("build every partition's graph: %v", err)
	}
	assertNoDDL := installDDLWitness(t, db)
	before := readReleaseWrites(t, db, false)
	nameServerConnections(t, env)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	instance := migrateRead[string](t, db, `select instance::text from server_processes`)
	testwait.Receive(t, "ten seconds of a ready server", time.After(10*time.Second))
	requireReadyz(t, p.url(""), time.Second)
	endServerConnectionsToReportStats(t, db)
	before.tableStats["dashboard_builds"]++
	assertReleaseWritesUnchanged(t, before, readReleaseWrites(t, db, false))
	assertNoDDL()
	if got := migrateRead[[]string](t, db, `select array_agg(instance::text) from server_processes`); len(got) != 1 || got[0] != instance {
		t.Errorf("server processes = %v, want only the registered instance %s", got, instance)
	}
}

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

//nolint:paralleltest // /readyz must answer within requireReadyz's one second, and a held read must end at /readyz's one-second bound (readyzTimeout) inside requireReadyz's two seconds: wall-clock bounds load could make a correct product miss.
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
			p.awaitLoggedLine(t, p.listeningWant())
			requireReadyz(t, p.url(""), time.Second)
			requireServedAsset(t, p)
			releaseWaitSnapshot(t, env, 0, "")
			migrateEmbeddedVersions(t, db)
			listening := p.logIndex(p.listeningWant())
			for _, message := range []string{
				"dispatch: filled artifact_version_counts for the artifacts stored before this release",
				"dispatch: published dashboard assets",
			} {
				if at := p.logIndex(logLine(message)); at < 0 || at >= listening {
					t.Errorf("%q did not precede listening:\n%s", message, p.Output.String())
				}
			}
		})
	}
	t.Run("optional index pending", func(t *testing.T) {
		ctx := testwait.Context(t)
		db := storetest.Open(t)
		env := stepEnvironment(t, db)
		delete(env, "DISPATCH_MIGRATE_STEP")
		migrateSQL(t, db, `drop index legion_current_tree_above;
			delete from schema_migrations where version = 20261221211037;`)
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
		p.awaitLoggedLine(t, p.listeningWant())
		testwait.Eventually(t, "the optional index's build waiting for the older snapshot", func() bool {
			return migrateRead[bool](t, db, `select exists (select from pg_stat_progress_create_index
				where datname = current_database() and relid = 'legion_current'::regclass
				and phase = 'waiting for old snapshots' and current_locker_pid = $1)`, holder.PgConn().PID())
		})
		pending := []string{"migration 20261221211037_legion_current_tree_above"}
		testwait.Eventually(t, "/readyz to name the pending optional index", func() bool {
			return readReadyz(t, p.url(""), 2*time.Second).matches(pending)
		})
		requireReadyz(t, p.url(""), 2*time.Second, pending...)
		if err := snapshot.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		waitReadyz(t, p)
		removeMiddleMigration(t, db)
		requireReadyz(t, p.url(""), time.Second)
	})
	t.Run("read error before ready", func(t *testing.T) {
		ctx := testwait.Context(t)
		db := storetest.Open(t)
		env := stepEnvironment(t, db)
		delete(env, "DISPATCH_MIGRATE_STEP")
		p := stepProcess(t, db, env)
		p.waitForLoggedLine(t, time.Minute, p.listeningWant())
		lock, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Rollback(context.Background()) }()
		if _, err := lock.Exec(ctx, `lock table release_pass_receipts in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		requireReadyz(t, p.url(""), 2*time.Second, "database")
		missing := removeMiddleMigration(t, db)
		if err := lock.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "/readyz to name the migration unrecorded after its failed read", func() bool {
			return readReadyz(t, p.url(""), 2*time.Second).matches([]string{missing})
		})
	})
}

const taskRunStartsEndedLine = `msg="dispatch: no stored document version owes its task run starts"`

func holdTaskRunStartsLease(t *testing.T, db *store.Store) (release func()) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1, hashtext('fill-task-run-starts'))`, duty.LeaseNamespace); err != nil {
		t.Fatalf("hold the task run starts fill's lease: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1, hashtext('fill-task-run-starts'))`, duty.LeaseNamespace); err != nil {
			t.Fatalf("give the task run starts fill's lease back: %v", err)
		}
	}
}

func taskRunStartsOwed(t *testing.T, db *store.Store) bool {
	t.Helper()
	owed, err := store.TaskRunStartsOwed(testwait.Context(t), db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return owed
}

func TestAStepOnServerIsReadyAndMigrateEndsWithTaskRunStartsOwed(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, db, `delete from release_pass_receipts where pass <> all($1::text[])`, []string{
		readiness.PassIssueLastEventFill, readiness.PassVersionCountsFill, readiness.PassPersonAnswersFill, readiness.PassDecisionsPhase1, readiness.PassParentStatusRepair,
	})
	seedReleaseFill(t, db, 1)
	const doc = "00000000-0000-0000-0000-000000000001"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n"
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, doc, task)
	migrateSQL(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2)`, doc, task)
	const stored = `
		select jsonb_object_agg(v.number, f.task_run_starts)::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`
	const none = `{"1": null, "2": null}`
	holdTaskRunStartsLease(t, db)

	p := stepProcess(t, db, env)
	p.awaitLoggedLine(t, p.listeningWant())
	readyz := testwait.Until(t, "/readyz to answer ready or to name a release pass", func() (readyzObservation, bool) {
		got := readReadyz(t, p.url(""), 2*time.Second)
		return got, got.Ready || slices.ContainsFunc(got.Missing, func(missing string) bool { return strings.HasPrefix(missing, "pass ") })
	})
	if !readyz.Ready {
		t.Errorf("/readyz with task run starts owed = %+v, want ready", readyz)
	}
	if got := migrateRead[string](t, db, stored, doc); got != none {
		t.Errorf("task run starts by version once the server is ready = %s, want none stored", got)
	}
	releaseResult(t, env, 0, "", "migrate")
	if got := migrateRead[string](t, db, stored, doc); got != none {
		t.Errorf("task run starts by version after migrate = %s, want none stored", got)
	}
}

func TestAStepOffServerFillsTaskRunStartsInTheBackground(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedReleaseFill(t, db, 1)
	const doc = "00000000-0000-0000-0000-000000000001"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n"
	const changed = ":::plan_task{#review steps=\"tester\"}\nReview the revised draft.\n:::\n"
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, doc, task)
	migrateSQL(t, db, `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1, 2, $2), ($1, 3, 'No tasks.'), ($1, 4, $2), ($1, 6, $2)`, doc, changed)
	release := holdTaskRunStartsLease(t, db)

	env := stepEnvironment(t, db)
	delete(env, "DISPATCH_MIGRATE_STEP")
	env["DISPATCH_TEST_BOOT_REPAIR_RETRY"] = "100ms"
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	if !taskRunStartsOwed(t, db) {
		t.Fatal("step-off Dispatch was ready with no task run starts owed: its start filled them before it listened")
	}
	release()
	p.WaitForOutput(t, taskRunStartsEndedLine)
	got := migrateRead[string](t, db, `
		select jsonb_object_agg(v.number, to_jsonb(f)->'task_run_starts')::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`, doc)
	const want = `{"1": {"review": 1}, "2": {"review": 1}, "3": {}, "4": {"review": 4}, "6": {"review": 6}}`
	if got != want {
		t.Errorf("step-off Dispatch's background fill stored task run starts %s, want %s", got, want)
	}
}

func seedUnreadableTaskVersions(t *testing.T, db *store.Store) (string, string) {
	t.Helper()
	seedReleaseFill(t, db, 2)
	const doc = "00000000-0000-0000-0000-000000000001"
	const otherDoc = "00000000-0000-0000-0000-000000000002"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n"
	const unreadable = task + "\n:::unknown\nHistorical content.\n:::\n"
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id in ($1, $3)`, doc, task, otherDoc)
	migrateSQL(t, db, `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1, 2, $2), ($1, 3, $3), ($1, 4, $2), ($1, 5, $3), ($1, 6, $2)`, doc, task, unreadable)
	migrateSQL(t, db, `
		insert into artifact_version_forms (version_id, schema_version)
		select id, 23 from artifact_versions where artifact_id = $1 and number in (3, 5)`, doc)
	return doc, otherDoc
}

func TestAStepOffServerFillsPastUnreadableTaskVersions(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	doc, otherDoc := seedUnreadableTaskVersions(t, db)
	const taskless = "00000000-0000-0000-0000-000000000003"
	const malformed = ":::unknown\nHistorical content.\n:::\n"
	const example = "```markdown\n:::plan_task{#example steps=\"tester\"}\nAn example.\n:::\n```\n"
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 3`, doc, malformed)
	migrateSQL(t, db, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'REL-1', 'REL', 'taskless', 'Taskless', 'doc', false, '{"kind":"session","id":"old"}')`, taskless)
	migrateSQL(t, db, `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1, 1, $2), ($1, 2, $3)`, taskless, malformed, example)

	env := stepEnvironment(t, db)
	delete(env, "DISPATCH_MIGRATE_STEP")
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	p.WaitForOutput(t, taskRunStartsEndedLine)

	got := migrateRead[string](t, db, `
		select jsonb_object_agg(v.number, f.task_run_starts)::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`, doc)
	const want = `{"1": {"review": 1}, "2": {"review": 1}, "3": null, "4": {"review": 4}, "5": null, "6": {"review": 6}}`
	if got != want {
		t.Errorf("stored starts by version = %s, want %s", got, want)
	}
	if !migrateRead[bool](t, db, `
		select f.task_run_starts ->> 'review' = '1'
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = 1`, otherDoc) {
		t.Error("Dispatch did not fill the other document")
	}
	if got := migrateRead[string](t, db, `
		select jsonb_agg(f.task_run_starts order by v.number)::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`, taskless); got != `[null, {}]` {
		t.Errorf("taskless history starts = %s, want none for the version that does not parse and an empty map after it", got)
	}
	reported := map[string][]string{}
	for _, line := range strings.Split(p.Output.String(), "\n") {
		for _, document := range []string{doc, taskless} {
			if strings.Contains(line, "ERROR") && strings.Contains(line, document) {
				reported[document] = append(reported[document], line)
			}
		}
	}
	if lines := reported[doc]; len(lines) != 1 || !strings.Contains(lines[0], "version=3") {
		t.Errorf("want one ERROR naming the document and its first unreadable version 3, got %q", lines)
	}
	if lines := reported[taskless]; len(lines) != 1 || !strings.Contains(lines[0], "version=1") {
		t.Errorf("want one ERROR naming the taskless history and its unreadable version 1, got %q", lines)
	}
}

func TestTheDecisionsPassRecordsItsEndWhenNothingIsOwed(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	build, err := identifyReleaseExecutable(binary)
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
				env["DISPATCH_TEST_HOLD_DECISIONS_STEP"] = "1"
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
	got := migrateRead[[]string](t, db, `select coalesce(array_agg(build order by build collate "C"), '{}')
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
	b := cmdtest.BuildStamped(t, "envoy-dispatch-decisions-b", "decisions-build-b", serverTag)
	aID, err := identifyReleaseExecutable(a)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := identifyReleaseExecutable(b)
	if err != nil || aID == bID {
		t.Fatalf("build IDs: A %q, B %q (%v), want different release builds", aID, bID, err)
	}
	releaseResult(t, env, 0, aID, "migrate")
	requireDecisionsReceipts(t, db, aID)
	for _, pass := range []string{readiness.PassIssueLastEventFill, readiness.PassVersionCountsFill, readiness.PassPersonAnswersFill} {
		if err := readiness.RecordPassReceipt(testwait.Context(t), db.Pool, pass, bID); err != nil {
			t.Fatal(err)
		}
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

	migrateSQL(t, db, migrateProject+`
		create function leave_old_ask() returns trigger language plpgsql as $$
		begin
			insert into asks (issue_key, author, question) values ('REL-1', '{"kind":"user","id":"operator@example.com"}', 'Still owed?');
			return new;
		end $$;
		create trigger leave_old_ask after insert on release_pass_receipts for each row
			when (new.pass = 'decisions-phase-1') execute function leave_old_ask();`)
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
