package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// graphTuplesCurrentInVersion is the version of graph_tuples_current_in's marked build, an index no
// later migration of the embedded set drops.
const graphTuplesCurrentInVersion = 20261220000107

// owedByALeftoverLine is the line the migration runner logs where, under the index build budget, it
// records a small marked build as owed because an INVALID index of its name stands on its table.
const owedByALeftoverLine = "dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it"

// The lines of the owed index build and of the overdue check the boot tests read: the store's line
// as the job starts a build, api's as the job's round finds its key held, and api's overdue line,
// the contract with the deployment's alert.
const (
	owedIndexBuildingLine   = "dispatch: building an owed index"
	owedIndexBuildWaitsLine = "dispatch: the owed index build waits; trying again later"
	indexBuildOverdueLine   = "dispatch: an index build is overdue"
)

// indexBuildJobOffSetting is the test setting that keeps a process from starting the owed index
// build. startDispatchProcessWith sets it on a run without the owable indexes unless the test names
// it, so a test that reads the job leaves it out by name.
const indexBuildJobOffSetting = "DISPATCH_TEST_INDEX_BUILD_JOB_OFF"

// An operator's command migrates under the index build budget (openMigratedWithoutBlockSchema): on
// a database migrated through the migration before graph_tuples_current_in's marked build, on which
// an INVALID index of that name stands, as a build cancelled in mid-build leaves one, and no
// transaction is open, envoy-dispatch backfill-block-ids, which opens through openMigrated and
// writes nothing there, exits 0 with that build's version and every later required one recorded
// (store.CheckRequiredVersions: the optional indexes stay to a serving process), the leftover still
// standing and not valid, and the leftover's own line in its output. The command
// runs as a child process of the built binary, which keeps the block schema it installs for its
// whole process out of this one. The control is the command's open without the budget, which drops
// the leftover and builds the index in the step, so the index is valid.
func TestAnOperatorCommandMigratesWithTheIndexBuildBudget(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	migrations := loadStoreMigrations(t)
	at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == graphTuplesCurrentInVersion })
	if at < 1 {
		t.Fatalf("the store's migrations hold %d at %d, want it after at least one other", graphTuplesCurrentInVersion, at)
	}
	before := migrations[at-1].Version
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d, the migration before %d", before, graphTuplesCurrentInVersion), func(databaseURL string) error {
		ctx := context.Background()
		opened, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer opened.Pool.Close()
		return opened.MigrateThrough(ctx, before)
	})
	databaseURL := databaseURLOf(t, database)
	pending, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		t.Fatalf("read the versions the database has still to apply: %v", err)
	}
	if want := migrations[at].Name; len(pending.Pending) != len(migrations)-at || pending.Pending[0] != want {
		t.Fatalf("the database has %v still to apply, want %s and every migration after it", pending.Pending, want)
	}
	leftover := leaveAnInvalidIndex(t, database, "graph_tuples_current_in", "create index concurrently graph_tuples_current_in on graph_tuples (to_kind, to_id)")

	code, out := runDispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), databaseURL, "backfill-block-ids")
	t.Logf("backfill-block-ids:\n%s", out)
	if code != 0 {
		t.Fatalf("backfill-block-ids exited %d, want 0", code)
	}
	check, err := store.CheckRequiredVersions(ctx, databaseURL)
	if err != nil {
		t.Fatalf("read the required versions the database has still to apply after the command: %v", err)
	}
	if len(check.Pending) != 0 {
		t.Errorf("after backfill-block-ids the database has %v still to apply, want %d and every later required version recorded", check.Pending, graphTuplesCurrentInVersion)
	}
	var oid uint32
	var valid bool
	if err := database.Pool.QueryRow(ctx, `select i.indexrelid, i.indisvalid from pg_index i
		where i.indexrelid = to_regclass('public.graph_tuples_current_in') and i.indrelid = 'public.graph_tuples'::regclass`).Scan(&oid, &valid); err != nil {
		t.Fatalf("read graph_tuples_current_in on graph_tuples from pg_index: %v", err)
	}
	if oid != leftover || valid {
		t.Errorf("graph_tuples_current_in is oid %d, valid %t; want the INVALID leftover %d still standing, the build owed", oid, valid, leftover)
	}
	var lines []string
	for line := range strings.Lines(out) {
		if strings.Contains(line, `msg="`+owedByALeftoverLine+`"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], " index=public.graph_tuples_current_in ") || !strings.Contains(lines[0], " table=public.graph_tuples") {
		t.Errorf("backfill-block-ids logged %q; want one line %q of index public.graph_tuples_current_in on public.graph_tuples", lines, owedByALeftoverLine)
	}
}

// A boot starts the owed index build and the overdue check (startStoreLoops). At bound 1 the boot's
// runner records the extra marked build ib_boot_k, on ib_boot_t, a table with rows, as owed, and
// once the process serves the job logs that it builds ib_boot_k and leaves it valid. With the job
// off (DISPATCH_TEST_INDEX_BUILD_JOB_OFF=1) and H holding ib_boot_t as a writer does, which would
// keep a build that started anyway in progress, the process logs no build, and a read of its
// overdue check after it serves reports ib_boot_k, owed longer than
// DISPATCH_TEST_INDEX_BUILD_OVERDUE's second, with no build of it in progress.
func TestABootStartsTheOwedIndexBuildAndTheOverdueCheck(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"DISPATCH_TEST_LARGE_TABLE_BYTES":         "1",
		"DISPATCH_TEST_MIGRATIONS":                extraMigrations(t, map[string]string{"29991231000001_ib_boot_k.up.sql": markedIndexBuild("ib_boot_k", "ib_boot_t (k)")}),
		"DISPATCH_TEST_INDEX_BUILD_RETRY":         "200ms",
		"DISPATCH_TEST_INDEX_BUILD_OVERDUE":       "1s",
		"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY": "1s",
	}
	t.Run("job", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		tableWithRows(t, database, "ib_boot_t")
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env, Without: []string{indexBuildJobOffSetting}})
		process.waitHealthy(t)
		process.awaitLog(t, `level=INFO msg="`+owedIndexBuildingLine+`"`, " index=public.ib_boot_k ")
		t.Log(process.logLines(`msg="`+owedIndexBuildingLine+`"`, " index=public.ib_boot_k ")[0])
		awaitValidIndex(t, database, "ib_boot_k")
	})
	t.Run("job_off", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		tableWithRows(t, database, "ib_boot_t")
		holdWriterLock(t, database, "ib_boot_t")
		off := maps.Clone(env)
		off[indexBuildJobOffSetting] = "1"
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: off})
		process.waitHealthy(t)
		read := awaitOverdueReads(t, process, "public.ib_boot_k", 1)
		t.Log(read[0])
		if !strings.Contains(read[0], " table=public.ib_boot_t ") || !strings.HasSuffix(read[0], " building=false") {
			t.Errorf("the overdue check's read after the process serves wrote %q; want ib_boot_k on public.ib_boot_t with no build in progress", read[0])
		}
		if lines := process.logLines(`msg="` + owedIndexBuildingLine + `"`); len(lines) != 0 {
			t.Errorf("a process with the job off logged %q; want no owed index build", lines)
		}
		if _, _, found := indexState(t, database, "ib_boot_k"); found {
			t.Error("ib_boot_k stands; want it owed and never built")
		}
	})
}

// c-index-later-migrations part (2): a process neither builds nor reports an index its build lists
// as no longer owed (DISPATCH_TEST_NO_LONGER_OWED_INDEXES). At bound 1 the boot's runner records two
// extra marked builds, each on a table with rows: ib_gone_x on ib_gone_t at the lower version, and
// ib_kept_x on ib_kept_t. ib_gone_x was never built, so it stands nowhere, and the setting lists it,
// while index_build_declarations holds its row, owed for an hour, as an earlier release that owed it
// declared it. H holds ib_kept_t as a writer does, so the job's build of ib_kept_x, once started,
// stays in progress. Over two reads of the overdue check, a second apart, the process reports
// ib_kept_x building at each, and logs neither a build nor an overdue line of ib_gone_x, which still
// stands nowhere, and its declaration is gone. The job builds in version order, so a job that
// ignored the list would build ib_gone_x before H held it at ib_kept_x; the control is a job and a
// check that read the owed set or the declarations without the list.
func TestAProcessNeitherBuildsNorReportsAnIndexNoLongerOwed(t *testing.T) {
	// Not parallel: bounded by wall time, the overdue check's reads a second apart, over which the
	// test reads that no line names ib_gone_x; dispatch_alone_test runs it with nothing beside it.
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	tableWithRows(t, database, "ib_gone_t")
	tableWithRows(t, database, "ib_kept_t")
	if _, err := database.Pool.Exec(ctx, `insert into index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
		values (29991231000001, 'public', 'ib_gone_t', 'ib_gone_x', false, now() - interval '1 hour')`); err != nil {
		t.Fatalf("declare ib_gone_x as an earlier release did: %v", err)
	}
	holdWriterLock(t, database, "ib_kept_t")
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_LARGE_TABLE_BYTES": "1",
		"DISPATCH_TEST_MIGRATIONS": extraMigrations(t, map[string]string{
			"29991231000001_ib_gone_x.up.sql": markedIndexBuild("ib_gone_x", "ib_gone_t (k)"),
			"29991231000002_ib_kept_x.up.sql": markedIndexBuild("ib_kept_x", "ib_kept_t (k)"),
		}),
		"DISPATCH_TEST_NO_LONGER_OWED_INDEXES":    "public.ib_gone_x",
		"DISPATCH_TEST_INDEX_BUILD_RETRY":         "200ms",
		"DISPATCH_TEST_INDEX_BUILD_OVERDUE":       "1s",
		"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY": "1s",
	}, Without: []string{indexBuildJobOffSetting}})
	process.waitHealthy(t)
	requireVersionsRecorded(t, database, 29991231000001, 29991231000002)
	for _, line := range awaitOverdueReads(t, process, "public.ib_kept_x", 2, " building=true") {
		t.Log(line)
	}
	for _, line := range []string{owedIndexBuildingLine, indexBuildOverdueLine} {
		if lines := process.logLines(`msg="`+line+`"`, " index=public.ib_gone_x "); len(lines) != 0 {
			t.Errorf("the process logged %q; want no %q of public.ib_gone_x, which its build owes no longer", lines, line)
		}
	}
	if _, _, found := indexState(t, database, "ib_gone_x"); found {
		t.Error("ib_gone_x stands; want it absent, its build owed no longer and never run")
	}
	var declared bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from index_build_declarations where schema = 'public' and index_name = 'ib_gone_x')`).Scan(&declared); err != nil {
		t.Fatalf("read ib_gone_x's declaration: %v", err)
	}
	if declared {
		t.Error("index_build_declarations still holds ib_gone_x; want the check's read to delete the row of an index its build lists as no longer owed")
	}
}

// c-index-declarations part (4): a process on a database migrated from empty by an open without the
// index build budget, so the step built every marked build whatever the machine's load, with no
// transaction held open, reports no index of that set overdue, and index_build_declarations holds
// no row for the four indexes later migrations of the set drop
// (store's TestAMigrationFromEmptyDeclaresNoIndexItsSetDrops). The process's boot, at bound 1,
// records the extra marked build ib_empty_k, on ib_empty_t, a table with rows, as owed, and with the
// job off (DISPATCH_TEST_INDEX_BUILD_JOB_OFF=1) and DISPATCH_TEST_INDEX_BUILD_OVERDUE at a second,
// each read of the overdue check, a second apart, reports it. The check writes each read's lines
// whole before its next read begins, so the third line of ib_empty_k follows every line of two
// whole reads, and over those the process writes no overdue line of another index; a process whose
// check never reads fails on ib_empty_k's lines. Each read leaves out a row whose index its own set
// drops, so a step that declared those four fails this test on the rows, which is its control.
func TestAProcessMigratedFromEmptyReportsNoIndexItsSetDrops(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	databaseURL := storetest.Empty(t)
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the empty database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the empty database through the embedded set without the budget: %v", err)
	}
	tableWithRows(t, database, "ib_empty_t")
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_LARGE_TABLE_BYTES":         "1",
		"DISPATCH_TEST_MIGRATIONS":                extraMigrations(t, map[string]string{"29991231000001_ib_empty_k.up.sql": markedIndexBuild("ib_empty_k", "ib_empty_t (k)")}),
		indexBuildJobOffSetting:                   "1",
		"DISPATCH_TEST_INDEX_BUILD_OVERDUE":       "1s",
		"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY": "1s",
	}})
	process.waitHealthy(t)
	for _, line := range awaitOverdueReads(t, process, "public.ib_empty_k", 3, " table=public.ib_empty_t ", " building=false") {
		t.Log(line)
	}
	others := slices.DeleteFunc(process.logLines(`msg="`+indexBuildOverdueLine+`"`), func(line string) bool {
		return strings.Contains(line, " index=public.ib_empty_k ")
	})
	if len(others) != 0 {
		t.Errorf("a process on a database migrated from empty wrote %q; want no index overdue but ib_empty_k, which its job, off, leaves owed", others)
	}
	rows, err := database.Pool.Query(ctx, `select format('%s.%s of version %s', schema, index_name, version) from index_build_declarations
		where index_name = any($1) order by index_name`, []string{"delivery_run_jobs_failed", "embeddings_window_embedded", "embeddings_window_unembedded", "issues_in_flight"})
	if err != nil {
		t.Fatalf("read index_build_declarations: %v", err)
	}
	declared, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read index_build_declarations: %v", err)
	}
	if len(declared) != 0 {
		t.Errorf("index_build_declarations holds %q, whose indexes later migrations of the set drop; want none of them", declared)
	}
}

// The server's open runs the step's index build budget (openServerStore, storeOpenOptions). At the
// default bound, the extra marked build of ib_budget_k on ib_budget_t, a small table with rows, on
// which an INVALID ib_budget_k stands, as a build cancelled in mid-build leaves one, with no
// transaction held open, is recorded as owed at once; a session of the test holds the owed index
// build's key (store.OwedIndexLockKey) from before the boot, so the job, which starts once the
// process serves, finds it held. The process serves with that version recorded, the leftover
// standing and not valid, and the leftover's own line logged; once the test frees the key, the
// job's next round, DISPATCH_TEST_INDEX_BUILD_RETRY later, drops the leftover and builds the index.
// The control is a boot whose open passes no budget, which drops the leftover and builds the index
// in the step, before it serves, and logs no line of the leftover.
func TestABootOpensWithTheStepsIndexBuildBudget(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	tableWithRows(t, database, "ib_budget_t")
	leftover := leaveAnInvalidIndex(t, database, "ib_budget_k", "create index concurrently ib_budget_k on ib_budget_t (k)")
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the key's holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.OwedIndexLockKey); err != nil {
		t.Fatalf("hold the owed index build's key: %v", err)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_MIGRATIONS":        extraMigrations(t, map[string]string{"29991231000001_ib_budget_k.up.sql": markedIndexBuild("ib_budget_k", "ib_budget_t (k)")}),
		"DISPATCH_TEST_INDEX_BUILD_RETRY": "200ms",
	}, Without: []string{indexBuildJobOffSetting}})
	process.waitHealthy(t)
	requireVersionsRecorded(t, database, 29991231000001)
	if oid, valid, found := indexState(t, database, "ib_budget_k"); !found || oid != leftover || valid {
		t.Errorf("once the process serves, ib_budget_k is oid %d, valid %t, found %t; want the INVALID leftover %d still standing, the build owed", oid, valid, found, leftover)
	}
	lines := process.logLines(`level=INFO msg="`+owedByALeftoverLine+`"`, " index=public.ib_budget_k ", " table=public.ib_budget_t")
	if len(lines) != 1 {
		t.Errorf("the boot logged %q; want one line %q of index public.ib_budget_k on public.ib_budget_t", lines, owedByALeftoverLine)
	}
	t.Log(lines)
	process.awaitLog(t, `msg="`+owedIndexBuildWaitsLine+`"`, "another session holds the owed index build's advisory lock")
	t.Log(process.logLines(`msg="` + owedIndexBuildWaitsLine + `"`)[0])
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.OwedIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("free the owed index build's key: %t, %v", freed, err)
	}
	if oid := awaitValidIndex(t, database, "ib_budget_k"); oid == leftover {
		t.Errorf("ib_budget_k turned valid under the leftover's oid %d; want the leftover dropped and the index built again", leftover)
	}
}

// A boot whose search indexes are missing, on a search_items as small as every test's, leaves them
// to the background task while another session builds a partial index (store.ErrIndexBuildDeferred),
// whose table scan their builds' last wait would wait for. With S building ib_scanned_p, a partial
// index of ib_scanned, held in its table scan, the process serves, logs at INFO before it listens
// that it leaves the search indexes to the background, and writes no ERROR; once the test ends S's
// build, the task's next try, DISPATCH_TEST_SEARCH_INDEX_RETRY later, builds them. A boot that took
// the deferral as a failed build would log it at ERROR.
func TestABootLeavesTheSearchIndexesToTheBackgroundBehindAPartialBuild(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	endScan := startPartialIndexScan(t, database, "ib_scanned_p", "ib_scanned")
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_SEARCH_INDEX_RETRY": (200 * time.Millisecond).String(),
	}})
	process.waitHealthy(t)
	output := process.Output.String()
	deferred := strings.Index(output, `level=INFO msg="`+searchIndexesDeferredLine+`"`)
	listening := strings.Index(output, process.listeningLine())
	if deferred < 0 || listening < 0 || deferred > listening {
		t.Fatalf("the boot's line %q is at %d of its output and its listening line at %d; want it at INFO before the process listens:\n%s",
			searchIndexesDeferredLine, deferred, listening, output)
	}
	t.Log(process.logLines(`msg="` + searchIndexesDeferredLine + `"`)[0])
	requireBootSearchIndexesReady(t, database, false, "while S scans")
	endScan()
	process.awaitLog(t, `msg="dispatch: built the search indexes in the background`)
	requireBootSearchIndexesReady(t, database, true, "once the background build logged its end")
	if lines := process.logLines("level=ERROR"); len(lines) != 0 {
		t.Errorf("the process wrote %q; want no ERROR", lines)
	}
}

// leaveAnInvalidIndex leaves an INVALID index named name on database, as a concurrent build
// cancelled in mid-build leaves one, and answers its oid: build, a create index concurrently of
// that name, waits for the snapshot of a repeatable read transaction this helper holds, and once
// pg_index lists the index the helper cancels the build and ends that transaction. It closes both
// of its sessions before it returns, so it leaves no transaction open on database.
func leaveAnInvalidIndex(t *testing.T, database *store.Store, name, build string) uint32 {
	t.Helper()
	ctx := testwait.Context(t)
	config := database.Pool.Config().ConnConfig
	holder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the snapshot's holder: %v", err)
	}
	defer holder.Close(context.Background())
	builder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the build of %s: %v", name, err)
	}
	defer builder.Close(context.Background())
	snapshot, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin the snapshot's transaction: %v", err)
	}
	if _, err := snapshot.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("take the snapshot: %v", err)
	}
	built := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, err := builder.Exec(context.Background(), build)
		built <- err
	}()
	// The snapshot's end is the end of the build's wait, so the build returns before builder closes
	// on every path, a failed wait included.
	defer func() {
		_ = snapshot.Rollback(context.Background())
		<-returned
	}()
	oid := testwait.Until(t, "an INVALID "+name+" while its build waits for the held snapshot", func() (uint32, bool) {
		var oid uint32
		var valid bool
		err := database.Pool.QueryRow(ctx, `select i.indexrelid, i.indisvalid from pg_index i
			join pg_class c on c.oid = i.indexrelid where c.relname = $1`, name).Scan(&oid, &valid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read %s from pg_index: %v", name, err)
		}
		return oid, !valid
	})
	if _, err := database.Pool.Exec(ctx, "select pg_cancel_backend($1)", builder.PgConn().PID()); err != nil {
		t.Fatalf("cancel the build of %s: %v", name, err)
	}
	if err := testwait.Receive(t, "the cancelled build of "+name+" to return", built); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the cancelled build of %s returned %v, want SQLSTATE 57014", name, err)
	}
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatalf("end the snapshot's transaction: %v", err)
	}
	return oid
}

// extraMigrations writes files, each named as a migration's file, into a directory of the test's
// own, and answers that directory, for DISPATCH_TEST_MIGRATIONS.
func extraMigrations(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatalf("write the migration %s: %v", name, err)
		}
	}
	return dir
}

// markedIndexBuild is a marked build of index on on, as the embedded set writes one.
func markedIndexBuild(index, on string) string {
	return "-- pgmigrate:non-transactional\ncreate index concurrently if not exists " + index + " on " + on + ";\n"
}

// tableWithRows makes table on database, an integer column k of ten rows.
func tableWithRows(t *testing.T, database *store.Store, table string) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, "create table "+table+" (k integer)"); err != nil {
		t.Fatalf("make %s: %v", table, err)
	}
	if _, err := database.Pool.Exec(ctx, "insert into "+table+" select generate_series(1, 10)"); err != nil {
		t.Fatalf("fill %s: %v", table, err)
	}
}

// holdWriterLock holds table in row exclusive mode, as a writer's open transaction does, on a
// session of the test's own until t ends. A concurrent build of an index of table makes the index's
// catalog entry and then waits for that writer, so pg_stat_progress_create_index lists the build in
// progress until t ends.
func holdWriterLock(t *testing.T, database *store.Store, table string) {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the writer of %s: %v", table, err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer's transaction on %s: %v", table, err)
	}
	if _, err := tx.Exec(ctx, "lock table "+table+" in row exclusive mode"); err != nil {
		t.Fatalf("hold %s in row exclusive mode: %v", table, err)
	}
}

// indexState is whether an index public.name stands on database, and, where it does, its oid and
// whether it is valid.
func indexState(t *testing.T, database *store.Store, name string) (oid uint32, valid, found bool) {
	t.Helper()
	err := database.Pool.QueryRow(testwait.Context(t), `select i.indexrelid, i.indisvalid from pg_index i
		where i.indexrelid = to_regclass($1)`, "public."+name).Scan(&oid, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, false
	}
	if err != nil {
		t.Fatalf("read %s from pg_index: %v", name, err)
	}
	return oid, valid, true
}

// awaitValidIndex waits until the index public.name is valid on database, and answers its oid.
func awaitValidIndex(t *testing.T, database *store.Store, name string) uint32 {
	t.Helper()
	return testwait.Until(t, "public."+name+" valid", func() (uint32, bool) {
		oid, valid, _ := indexState(t, database, name)
		return oid, valid
	})
}

// awaitOverdueReads waits until process has written, after the wait begins, reads more overdue
// lines for index, its schema and name, each holding all of parts too: one line for each read of
// the overdue check that finds it overdue. It answers those lines.
func awaitOverdueReads(t *testing.T, process *dispatchProcess, index string, reads int, parts ...string) []string {
	t.Helper()
	match := append([]string{`level=ERROR msg="` + indexBuildOverdueLine + `"`, " index=" + index + " "}, parts...)
	before := len(process.logLines(match...))
	lines := testwait.Until(t, fmt.Sprintf("%d reads of the overdue check to report %s %q", reads, index, parts), func() (withOutput[[]string], bool) {
		lines := process.logLines(match...)
		return readWith(lines, process.Output), len(lines) >= before+reads
	})
	return lines.read[before:]
}

// requireVersionsRecorded fails t unless schema_migrations on database records each of versions.
func requireVersionsRecorded(t *testing.T, database *store.Store, versions ...int64) {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := database.Pool.Query(ctx, "select version from schema_migrations where version = any($1) order by version", versions)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !slices.Equal(recorded, versions) {
		t.Errorf("schema_migrations records %v of %v; want each", recorded, versions)
	}
}

// startPartialIndexScan makes table, an integer column id of 60,000 rows, and starts on a session
// of the test's own a concurrent build of index, a partial index of id whose predicate calls
// ib_sleep_row, an immutable function that sleeps 5 ms a row, so the build stays in its table scan
// for five minutes. It waits until pg_stat_progress_create_index shows that build scanning table in
// the test's database, and answers the function that cancels the build and waits for its end, which
// the test's end calls too.
func startPartialIndexScan(t *testing.T, database *store.Store, index, table string) (end func()) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `create function ib_sleep_row(i integer) returns boolean
		language plpgsql immutable as $$ begin perform pg_sleep(0.005); return true; end $$`); err != nil {
		t.Fatalf("make ib_sleep_row: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "create table "+table+" as select generate_series(1, 60000) id"); err != nil {
		t.Fatalf("make %s: %v", table, err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the partial build of %s: %v", index, err)
	}
	pid := conn.PgConn().PID()
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(context.Background(), "create index concurrently "+index+" on "+table+" (id) where ib_sleep_row(id)")
		done <- err
	}()
	ended := false
	end = func() {
		t.Helper()
		if ended {
			return
		}
		ended = true
		if _, err := database.Pool.Exec(context.Background(), "select pg_cancel_backend($1)", pid); err != nil {
			t.Fatalf("cancel the partial build of %s: %v", index, err)
		}
		if err := testwait.Receive(t, "the cancelled partial build of "+index+" to return", done); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("the cancelled partial build of %s returned %v, want SQLSTATE 57014", index, err)
		}
		conn.Close(context.Background())
	}
	t.Cleanup(end)
	testwait.Until(t, fmt.Sprintf("the partial build of %s to scan %s", index, table), func() (struct{}, bool) {
		var scanning bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_progress_create_index
			where pid = $1 and relid = to_regclass($2) and phase = 'building index: scanning table'
			  and datid = (select oid from pg_database where datname = current_database()))`, pid, table).Scan(&scanning)
		return struct{}{}, err == nil && scanning
	})
	return end
}

// runDispatchCommand runs one subcommand of a build against databaseURL, in a home of its own and
// with nothing of the caller's environment, and answers its exit code and its whole output.
func runDispatchCommand(t *testing.T, binary, databaseURL string, args ...string) (int, string) {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(binary, args...)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_NATS_DISABLED=1",
	}
	sort.Strings(cmd.Env)
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run %s %s: %v\n%s", filepath.Base(binary), strings.Join(args, " "), err, out)
	}
	return code, strings.TrimRight(string(out), "\n")
}
