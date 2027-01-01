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

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const graphTuplesCurrentInVersion = 20261220000107

const owedByALeftoverLine = "dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it"

const (
	owedIndexBuildingLine   = "dispatch: building an owed index"
	owedIndexBuildWaitsLine = "dispatch: the owed index build waits; trying again later"
	indexBuildOverdueLine   = "dispatch: an index build is overdue"
)

const indexBuildJobOffSetting = "DISPATCH_TEST_INDEX_BUILD_JOB_OFF"

// An operator's command migrates under the index build budget (openMigratedWithoutBlockSchema): on
// a clone of the migrated template whose record of graph_tuples_current_in's marked build is
// deleted, on which an INVALID index of that name stands in place of the built one, as a build
// cancelled in mid-build leaves one, and no transaction is open, envoy-dispatch backfill-block-ids,
// which opens through openMigrated and writes nothing there, exits 0 with that build's version
// recorded and no version still to apply (store.CheckVersions), the leftover still standing and not
// valid, and the leftover's
// own line in its output. The clone comes from the template every test of the binary shares, since
// a template migrated through an earlier version is built for this test alone, and its migrations
// alone took most of the binary's deadline on a loaded node. The command runs as a child process of
// the built binary, which keeps the block schema it installs for its whole process out of this one.
// The control is the command's open without the budget, which drops the leftover and builds the
// index in the step, so the index is valid.
func TestAnOperatorCommandMigratesWithTheIndexBuildBudget(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	migrations := loadStoreMigrations(t)
	at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == graphTuplesCurrentInVersion })
	if at < 0 {
		t.Fatalf("the store's migrations hold no version %d", graphTuplesCurrentInVersion)
	}
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, "drop index graph_tuples_current_in"); err != nil {
		t.Fatalf("drop graph_tuples_current_in, which the template built: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "delete from schema_migrations where version = $1", graphTuplesCurrentInVersion); err != nil {
		t.Fatalf("delete the record of %d: %v", graphTuplesCurrentInVersion, err)
	}
	databaseURL := databaseURLOf(t, database)
	pending, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		t.Fatalf("read the versions the database has still to apply: %v", err)
	}
	if want := migrations[at].Name; !slices.Equal(pending.Pending, []string{want}) {
		t.Fatalf("the database has %v still to apply, want %s alone", pending.Pending, want)
	}
	leftover := leaveAnInvalidIndex(t, database, "graph_tuples_current_in", "create index concurrently graph_tuples_current_in on graph_tuples (to_kind, to_id)")

	code, out := runDispatchCommand(t, cmdtest.Build(t, "envoy-dispatch", serverTag), databaseURL, "backfill-block-ids")
	t.Logf("backfill-block-ids:\n%s", out)
	if code != 0 {
		t.Fatalf("backfill-block-ids exited %d, want 0", code)
	}
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		t.Fatalf("read the versions the database has still to apply after the command: %v", err)
	}
	if len(check.Pending) != 0 {
		t.Errorf("after backfill-block-ids the database has %v still to apply, want %d recorded and none", check.Pending, graphTuplesCurrentInVersion)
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
	var lines []dispatchlog.Line
	for _, line := range dispatchlog.ServerLines(out) {
		if line.Message == owedByALeftoverLine {
			lines = append(lines, line)
		}
	}
	if want := logLine(owedByALeftoverLine, "index", "public.graph_tuples_current_in", "table", "public.graph_tuples"); len(lines) != 1 || !want.holds(lines[0]) {
		t.Errorf("backfill-block-ids logged %q; want one line of %s", rawLines(lines), want)
	}
}

// A boot starts the owed index build (startStoreLoops) and the overdue check (openDatabase). At
// bound 1 the boot's runner records the extra marked build ib_boot_k, on ib_boot_t, a table with
// rows, as owed, and once the process serves the job logs that it builds ib_boot_k and leaves it
// valid. With the job off (DISPATCH_TEST_INDEX_BUILD_JOB_OFF=1) and H holding ib_boot_t as a writer
// does, which would keep a build that started anyway in progress, the process logs no build, and a
// read of its overdue check after it serves reports ib_boot_k, owed longer than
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
		database := storetest.Open(t)
		tableWithRows(t, database, "ib_boot_t")
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env, Without: []string{indexBuildJobOffSetting}})
		process.waitHealthy(t)
		building := logLine(owedIndexBuildingLine, "index", "public.ib_boot_k").at("INFO")
		process.awaitLoggedLine(t, building)
		t.Log(process.linesMatching(building)[0].Raw)
		awaitValidIndex(t, database, "ib_boot_k")
	})
	t.Run("job_off", func(t *testing.T) {
		database := storetest.Open(t)
		tableWithRows(t, database, "ib_boot_t")
		holdWriterLock(t, database, "ib_boot_t")
		off := maps.Clone(env)
		off[indexBuildJobOffSetting] = "1"
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: off})
		process.waitHealthy(t)
		read := awaitOverdueReads(t, process, "public.ib_boot_k", 1)
		t.Log(read[0].Raw)
		if !logLine(indexBuildOverdueLine, "table", "public.ib_boot_t", "building", "false").holds(read[0]) {
			t.Errorf("the overdue check's read after the process serves wrote %q; want ib_boot_k on public.ib_boot_t with no build in progress", read[0].Raw)
		}
		if lines := process.linesMatching(logLine(owedIndexBuildingLine)); len(lines) != 0 {
			t.Errorf("a process with the job off logged %q; want no owed index build", rawLines(lines))
		}
		if _, _, found := indexState(t, database, "ib_boot_k"); found {
			t.Error("ib_boot_k stands; want it owed and never built")
		}
	})
}

// On a database migrated from empty by an open without the index
// build budget and with the size bound at its default, with no transaction held open,
// index_build_declarations holds, right after that migration and before any process runs on the
// database, no row for issues_in_flight, which a later migration drops and store.RetiredIndexes
// retires, nor for the other three indexes RetiredIndexes lists with the migration that drops each
// (store's TestAMigrationFromEmptyDeclaresNoIndexItsSetRetires); and a process on that database
// reports no index of that set overdue. It runs on two databases. One migrates through the whole
// embedded set, as a new deployment does: its newest baseline covers the builds of issues_in_flight
// and graph_tuples_current_in, which it gets inside the baseline, so it holds no row for either.
// The other migrates through the set's files without its baselines (MigrateVersions), so the step
// builds every marked build whatever the machine's load and declares graph_tuples_current_in. The
// process's boot, at bound 1, records the extra marked build ib_empty_k, on ib_empty_t, a table with
// rows, as owed, and with the job off (DISPATCH_TEST_INDEX_BUILD_JOB_OFF=1) and
// DISPATCH_TEST_INDEX_BUILD_OVERDUE at a second, each read of the overdue check, a second apart,
// reports it. The check writes each read's lines whole before its next read begins, so the third
// line of ib_empty_k follows every line of two whole reads, and over those the process writes no
// overdue line of another index; a process whose check never reads fails on ib_empty_k's lines. A
// step that declares a row whatever its own set retires leaves issues_in_flight's row on the second
// database, which the read before the process finds, and fails this test, which is its control; it
// cannot fail on the first, whose baseline builds issues_in_flight outside the step.
func TestAProcessMigratedFromEmptyReportsNoIndexItsSetRetires(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		baselines bool
	}{
		{"through the baseline", true},
		{"file by file", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			databaseURL := storetest.Empty(t)
			database, err := store.Open(ctx, databaseURL)
			if err != nil {
				t.Fatalf("open the empty database: %v", err)
			}
			t.Cleanup(database.Pool.Close)
			if row.baselines {
				if err := database.Migrate(ctx); err != nil {
					t.Fatalf("migrate the empty database through the embedded set without the budget: %v", err)
				}
			} else {
				set, err := store.EmbeddedMigrations()
				if err != nil {
					t.Fatal(err)
				}
				var files []int
				for _, migration := range set {
					if migration.Baseline == nil {
						files = append(files, migration.Version)
					}
				}
				if _, err := storetest.MigrateVersions(ctx, database, files); err != nil {
					t.Fatalf("migrate the empty database through the embedded set's files without the budget: %v", err)
				}
			}
			rows, err := database.Pool.Query(ctx, `select index_name from index_build_declarations
				where index_name = any($1) order by index_name`, []string{"delivery_run_jobs_failed", "embeddings_window_embedded", "embeddings_window_unembedded", "graph_tuples_current_in", "issues_in_flight"})
			if err != nil {
				t.Fatalf("read index_build_declarations: %v", err)
			}
			declared, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read index_build_declarations: %v", err)
			}
			want := []string{}
			if !row.baselines {
				want = []string{"graph_tuples_current_in"}
			}
			if !slices.Equal(declared, want) {
				t.Errorf("right after the migration from empty, index_build_declarations holds %q of graph_tuples_current_in and the indexes store.RetiredIndexes retires; want %q", declared, want)
			}
			if !row.baselines {
				var version int64
				var schema, table string
				var owedSinceApplied bool
				if err := database.Pool.QueryRow(ctx, `select d.version, d.schema, d.table_name,
						coalesce(d.owed_since = (select m.applied_at from schema_migrations m where m.version = d.version), false)
					from index_build_declarations d where d.index_name = 'graph_tuples_current_in'`).Scan(&version, &schema, &table, &owedSinceApplied); err != nil {
					t.Fatalf("read graph_tuples_current_in's declaration: %v", err)
				}
				if version != 20261220000107 || schema != "public" || table != "graph_tuples" || !owedSinceApplied {
					t.Errorf("after every file graph_tuples_current_in is declared by version %d on %s.%s, owed since that version's applied_at = %t; want 20261220000107 on public.graph_tuples, true", version, schema, table, owedSinceApplied)
				}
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
			for _, line := range awaitOverdueReads(t, process, "public.ib_empty_k", 3, "table", "public.ib_empty_t", "building", "false") {
				t.Log(line.Raw)
			}
			others := slices.DeleteFunc(process.linesMatching(logLine(indexBuildOverdueLine)), logLine(indexBuildOverdueLine, "index", "public.ib_empty_k").holds)
			if len(others) != 0 {
				t.Errorf("a process on a database migrated from empty wrote %q; want no index overdue but ib_empty_k, which its job, off, leaves owed", rawLines(others))
			}
		})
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
	leftoverOwed := logLine(owedByALeftoverLine, "index", "public.ib_budget_k", "table", "public.ib_budget_t").at("INFO")
	lines := process.linesMatching(leftoverOwed)
	if len(lines) != 1 {
		t.Errorf("the boot logged %q; want one line of %s", rawLines(lines), leftoverOwed)
	}
	t.Log(rawLines(lines))
	waits := logLine(owedIndexBuildWaitsLine).holding("why", "another session holds the owed index build's advisory lock")
	process.awaitLoggedLine(t, waits)
	t.Log(process.linesMatching(waits)[0].Raw)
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
// that it leaves the search indexes to the background, and writes no ERROR about them; once the test
// ends S's build, the task's next try, DISPATCH_TEST_SEARCH_INDEX_RETRY later, builds them. A boot
// that took the deferral as a failed build would log it at ERROR.
func TestABootLeavesTheSearchIndexesToTheBackgroundBehindAPartialBuild(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	endScan := startPartialIndexScan(t, database, "ib_scanned_p", "ib_scanned")
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_SEARCH_INDEX_RETRY": (200 * time.Millisecond).String(),
	}})
	process.waitHealthy(t)
	deferred := process.logIndex(logLine(searchIndexesDeferredLine).at("INFO"))
	listening := process.logIndex(process.listeningWant())
	if deferred < 0 || listening < 0 || deferred > listening {
		t.Fatalf("the boot's line %q is line %d of its log and its listening line is line %d; want it at INFO before the process listens:\n%s",
			searchIndexesDeferredLine, deferred, listening, process.Output.String())
	}
	t.Log(process.serverLines()[deferred].Raw)
	requireBootSearchIndexesReady(t, database, false, "while S scans")
	endScan()
	process.awaitLoggedLine(t, logLineStarting("dispatch: built the search indexes in the background"))
	requireBootSearchIndexesReady(t, database, true, "once the background build logged its end")
	namesSearchIndex := func(line dispatchlog.Line) bool { return strings.Contains(line.Raw, "the search index") }
	if lines := process.linesMatching(logLineStarting("").at("ERROR").where("naming the search index", namesSearchIndex)); len(lines) != 0 {
		t.Errorf("the process wrote %q; want no ERROR about the search indexes", rawLines(lines))
	}
}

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

func markedIndexBuild(index, on string) string {
	return "-- pgmigrate:non-transactional\ncreate index concurrently if not exists " + index + " on " + on + ";\n"
}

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

func awaitValidIndex(t *testing.T, database *store.Store, name string) uint32 {
	t.Helper()
	return testwait.Until(t, "public."+name+" valid", func() (uint32, bool) {
		oid, valid, _ := indexState(t, database, name)
		return oid, valid
	})
}

func awaitOverdueReads(t *testing.T, process *dispatchProcess, index string, reads int, attrs ...string) []dispatchlog.Line {
	t.Helper()
	overdue := logLine(indexBuildOverdueLine, "index", index).with(attrs...).at("ERROR")
	before := len(process.linesMatching(overdue))
	lines := testwait.Until(t, fmt.Sprintf("%d reads of the overdue check to log %s", reads, overdue), func() (withOutput[[]dispatchlog.Line], bool) {
		lines := process.linesMatching(overdue)
		return readWith(lines, process.Output), len(lines) >= before+reads
	})
	return lines.read[before:]
}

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
	if _, err := conn.Exec(ctx, "set statement_timeout = 0"); err != nil {
		t.Fatalf("lift the role's statement_timeout from the partial build of %s: %v", index, err)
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
