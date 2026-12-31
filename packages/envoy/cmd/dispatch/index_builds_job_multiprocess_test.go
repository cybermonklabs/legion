//go:build multiprocess

package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// c-index-builds part (1). On a database migrated up to the marked build of ib_things_kind on
// ib_things, a table of 1,000 rows, while H, a session of the test's own, holds an older snapshot
// (holdOlderSnapshot), migrate at bound 1 records the build as owed and exits 0 within 10 s of its
// start; a step-on server of the same settings then answers ready on /readyz while its job's build
// of the index waits for H, so the catalog reads the index not valid.
//
//nolint:paralleltest // bounded by wall time, migrate's exit within 10 s of its start.
func TestIndexBuildMigrateRecordsALargeBuildAndTheServerIsReadyBeforeItEnds(t *testing.T) {
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, thingsTable), 0))
	holdOlderSnapshot(t, rig.database)
	env := rig.env(indexBuildMigrations(t, thingsTable, thingsKind), 1)
	code, output, took := rig.migrate(t, env)
	requireMigrateRan(t, code, output, took, 0, 10*time.Second)
	if !logLine(largeBuildOwedLine, "index", "public.ib_things_kind").in(output) {
		t.Errorf("migrate logged no line %q of public.ib_things_kind", largeBuildOwedLine)
	}
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2))
	server := startDispatchProcessWith(t, rig.url, stepOnProcessEnv(env))
	waitReadyz(t, server)
	pid := waitForBuild(t, rig.database, "ib_things_kind")
	requireBuiltByTheJob(t, rig.database, pid)
	requireNotValid(t, rig.database, "ib_things_kind", "while the server's job builds it behind H")
}

// c-index-builds part (2). With part (1)'s build in progress in a job process's backend, behind H,
// migrate applies a transactional migration that takes ACCESS EXCLUSIVE on ib_things, adding a
// column, then a marked concurrent drop of ib_things_other, an index of the same table that no
// marked build declares. Both are recorded and migrate exits 0 inside a concurrent build's lock
// bound (pgmigrate.IndexBuildLockTimeout), since its watch cancels the job's build, which holds the
// table, rather than wait for it; once migrate has exited the job builds the index again.
func TestIndexBuildTheBuildGivesWayToTheMigrationsThatWaitForIt(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, thingsTable), 0))
	holdOlderSnapshot(t, rig.database)
	env := rig.env(indexBuildMigrations(t, thingsTable, thingsKind), 1)
	rig.mustMigrate(t, env)
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	process := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	process.waitHealthy(t)
	first := waitForBuild(t, rig.database, "ib_things_kind")
	code, output, took := rig.migrate(t, rig.env(indexBuildMigrations(t, thingsTable, thingsKind,
		"alter table ib_things add column note text;",
		"-- pgmigrate:non-transactional\ndrop index concurrently if exists ib_things_other;\n"), 1))
	requireMigrateRan(t, code, output, took, 0, pgmigrate.IndexBuildLockTimeout)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(3), indexBuildVersion(4))
	if _, _, found := indexState(t, rig.database, "ib_things_other"); found {
		t.Error("ib_things_other stands; want the marked drop applied")
	}
	again := waitForBuild(t, rig.database, "ib_things_kind")
	if again == first {
		t.Errorf("the build of ib_things_kind is pid %d's still; want the job's build after migrate's", first)
	}
	requireBuiltByTheJob(t, rig.database, again)
}

// c-index-builds part (3). With part (1)'s build in progress in P1's backend, behind H, migrate
// applies a migration of another table and one that inserts rows into ib_things, neither of which
// waits for the build's lock; P1 is stopped with SIGTERM, and P2, started after it, finds the
// job's key held by the build's backend, which outlived P1. Throughout, that backend's build is
// the one build of the index, and once H ends it leaves the index valid within a minute.
func TestIndexBuildGoesOnAcrossMigrationsThatDoNotBlockItAndAProcessRestart(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, thingsTable), 0))
	release := holdOlderSnapshot(t, rig.database)
	env := rig.env(indexBuildMigrations(t, thingsTable, thingsKind), 1)
	rig.mustMigrate(t, env)
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	p1 := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	p1.waitHealthy(t)
	pid := waitForBuild(t, rig.database, "ib_things_kind")
	requireBuiltByTheJob(t, rig.database, pid)
	later := rig.env(indexBuildMigrations(t, thingsTable, thingsKind,
		"create table ib_other (x integer);",
		"insert into ib_things select i, i % 7 from generate_series(1001, 2000) i;"), 1)
	later["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	rig.mustMigrate(t, later)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(3), indexBuildVersion(4))
	requireBuilds(t, rig.database, "ib_things_kind", pid, "once migrate has exited")
	p1.Terminate(t)
	p1.WaitExit(t, "SIGTERM")
	requireBuilds(t, rig.database, "ib_things_kind", pid, "once P1 has exited")
	p2 := startDispatchProcessWith(t, rig.url, jobProcessEnv(later))
	p2.waitHealthy(t)
	waits := logLine(owedIndexBuildWaitsLine).holding("why", "another session holds the owed index build's advisory lock")
	p2.awaitLoggedLine(t, waits)
	t.Log(p2.linesMatching(waits)[0].Raw)
	requireBuilds(t, rig.database, "ib_things_kind", pid, "once P2 has found the job's key held")
	release()
	awaitValidIndexWithin(t, rig.database, "ib_things_kind", time.Now(), time.Minute)
	if lines := p2.linesMatching(logLine(owedIndexBuildingLine, "index", "public.ib_things_kind")); len(lines) != 0 {
		t.Errorf("P2 logged %q; want no second build of ib_things_kind", rawLines(lines))
	}
}

// c-index-builds part (4). A marked unique build of ib_dupes_k over ib_dupes, two rows sharing its
// key, recorded owed at bound 1, fails in the job's first round: the process writes the failed
// line once, with the index and SQLSTATE 23505, and leaves no index of the name. Each later round
// takes the index alone and builds nothing: the test counts five of them by the round's line for
// ib_dupes_y_k, a later owed build that a build of its table by a session of the test's own
// (holdABuildOf) defers at each round, and the process still holds one failed line and one
// building line of ib_dupes_k. The subtest alert filters holds the deployment's failed filter to
// the failed line.
func TestIndexBuildAUniqueBuildOverSharedKeysWritesTheFailedLineOnce(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	env := rig.env(indexBuildMigrations(t,
		`create table ib_dupes (k integer);
insert into ib_dupes values (1), (1);
create table ib_dupes_y (k integer);
insert into ib_dupes_y select generate_series(1, 10);
`,
		"-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_dupes_k on ib_dupes (k);\n",
		markedIndexBuild("ib_dupes_y_k", "ib_dupes_y (k)")), 1)
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	rig.mustMigrate(t, env)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2), indexBuildVersion(3))
	holdABuildOf(t, rig.database, "ib_dupes_y")
	process := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	process.waitHealthy(t)
	failed := logLineStarting("", "index", "public.ib_dupes_k", "sqlstate", "23505").at("ERROR")
	process.awaitLoggedLine(t, failed)
	line := process.linesMatching(failed)[0]
	t.Log(line.Raw)
	if line.Message != indexBuildFailedLine {
		t.Errorf("the process wrote %q for the failed build of ib_dupes_k; want the line %q", line.Raw, indexBuildFailedLine)
	}
	awaitFiveWaitingRounds(t, process, process.logIndex(failed), "public.ib_dupes_y_k: an index build of public.ib_dupes_y is in progress")
	if lines := process.linesMatching(failed); len(lines) != 1 {
		t.Errorf("after five more rounds the process holds %d failed lines of ib_dupes_k; want one: %q", len(lines), rawLines(lines))
	}
	if lines := process.linesMatching(logLine(owedIndexBuildingLine, "index", "public.ib_dupes_k")); len(lines) != 1 {
		t.Errorf("after five more rounds the process logged %q; want one build of ib_dupes_k", rawLines(lines))
	}
	if _, _, found := indexState(t, rig.database, "ib_dupes_k"); found {
		t.Error("ib_dupes_k stands; want the failed build's INVALID index dropped")
	}
	checkAlertFilters(t, line.Raw, "failed")
}

func awaitFiveWaitingRounds(t *testing.T, process *dispatchProcess, after int, why string) {
	t.Helper()
	waits := logLine(owedIndexBuildWaitsLine).holding("why", why)
	testwait.Until(t, "five rounds of the job after its last failed line", func() (withOutput[int], bool) {
		rounds := 0
		for _, line := range process.serverLines()[after+1:] {
			if waits.holds(line) {
				rounds++
			}
		}
		return readWith(rounds, process.Output), rounds >= 5
	})
}

// c-index-builds part (4), the builds a later migration broke. At bound 1, the marked builds of
// ib_col_k on ib_col_t (k), ib_drop_k on ib_drop_t (k) and ib_move_k on ib_move_t (k), tables of
// rows, are recorded owed, and later migrations drop ib_col_t's column k, drop ib_drop_t and rename
// ib_move_t: the owed set keeps all three, whatever stands. A job process writes the failed line of
// ib_col_k once with SQLSTATE 42703, and of ib_drop_k and ib_move_k once each with 42P01. Each later
// round takes them alone and builds nothing: the test counts five rounds by the round's line for
// ib_hold_k, a later owed build that a build of its table by a session of the test's own
// (holdABuildOf) defers at each round, and the process still holds one failed line and one building
// line of each. The control is an owed set that filters on whether a table stands, which writes no
// line of ib_drop_k or ib_move_k.
func TestIndexBuildABuildWhoseTableOrColumnALaterMigrationTookWritesTheFailedLine(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	env := rig.env(indexBuildMigrations(t,
		`create table ib_col_t (k integer, n integer);
insert into ib_col_t select g, g from generate_series(1, 10) g;
create table ib_drop_t (k integer);
insert into ib_drop_t select generate_series(1, 10);
create table ib_move_t (k integer);
insert into ib_move_t select generate_series(1, 10);
create table ib_hold_t (k integer);
insert into ib_hold_t select generate_series(1, 10);
`,
		markedIndexBuild("ib_col_k", "ib_col_t (k)"),
		markedIndexBuild("ib_drop_k", "ib_drop_t (k)"),
		markedIndexBuild("ib_move_k", "ib_move_t (k)"),
		"alter table ib_col_t drop column k;\ndrop table ib_drop_t;\nalter table ib_move_t rename to ib_moved_t;\n",
		markedIndexBuild("ib_hold_k", "ib_hold_t (k)")), 1)
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	rig.mustMigrate(t, env)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2), indexBuildVersion(3), indexBuildVersion(4), indexBuildVersion(5), indexBuildVersion(6))
	holdABuildOf(t, rig.database, "ib_hold_t")
	process := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	process.waitHealthy(t)
	failures := []struct{ index, table, sqlstate string }{
		{"public.ib_col_k", "public.ib_col_t", "42703"},
		{"public.ib_drop_k", "public.ib_drop_t", "42P01"},
		{"public.ib_move_k", "public.ib_move_t", "42P01"},
	}
	failedLine := func(index, table, sqlstate string) lineWant {
		return logLine(indexBuildFailedLine, "index", index, "table", table, "sqlstate", sqlstate)
	}
	last := 0
	for _, failure := range failures {
		failed := failedLine(failure.index, failure.table, failure.sqlstate)
		process.awaitLoggedLine(t, failed)
		line := process.linesMatching(failed)[0]
		t.Log(line.Raw)
		if line.Level != "ERROR" {
			t.Errorf("the failed line of %s is %q; want it at ERROR", failure.index, line.Raw)
		}
		last = max(last, process.logIndex(failed))
	}
	awaitFiveWaitingRounds(t, process, last, "public.ib_hold_k: an index build of public.ib_hold_t is in progress")
	for _, failure := range failures {
		if lines := process.linesMatching(failedLine(failure.index, failure.table, failure.sqlstate)); len(lines) != 1 {
			t.Errorf("after five more rounds the process holds %d failed lines of %s; want one: %q", len(lines), failure.index, rawLines(lines))
		}
		if lines := process.linesMatching(logLine(owedIndexBuildingLine, "index", failure.index)); len(lines) != 1 {
			t.Errorf("after five more rounds the process logged %q; want one build of %s", rawLines(lines), failure.index)
		}
	}
}

// c-index-builds part (6), at B. At the store's own bound, with H holding an older snapshot and the
// small-build budget shortened to B (stalledSmallBuildsBudget) by its setting, one migrate run of
// three marked builds of small tables spends the run's one budget on the first build, which waits
// for H, and records all three as owed: it exits 0 at least B and at most 2B after its start, none
// valid. A job process builds the three within a minute of H's end.
//
//nolint:paralleltest // bounded by wall time, migrate's exit B to 2B after its start.
func TestIndexBuildThreeStalledSmallBuildsSpendTheStepsBudget(t *testing.T) {
	t.Logf("B, which %s sets, is %s", smallIndexBuildBudgetSetting, stalledSmallBuildsBudget)
	rig := newIndexBuildRig(t)
	tables := `create table ib_small_a (k integer);
create table ib_small_b (k integer);
create table ib_small_c (k integer);
insert into ib_small_a select generate_series(1, 10);
insert into ib_small_b select generate_series(1, 10);
insert into ib_small_c select generate_series(1, 10);
`
	builds := []string{tables, markedIndexBuild("ib_small_a_k", "ib_small_a (k)"), markedIndexBuild("ib_small_b_k", "ib_small_b (k)"), markedIndexBuild("ib_small_c_k", "ib_small_c (k)")}
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, tables), 0))
	release := holdOlderSnapshot(t, rig.database)
	env := withSmallIndexBuildBudget(rig.env(indexBuildMigrations(t, builds...), 0), stalledSmallBuildsBudget)
	code, output, took := rig.migrate(t, env)
	requireMigrateRan(t, code, output, took, stalledSmallBuildsBudget, 2*stalledSmallBuildsBudget)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2), indexBuildVersion(3), indexBuildVersion(4))
	small := []string{"ib_small_a_k", "ib_small_b_k", "ib_small_c_k"}
	for _, index := range small {
		requireNotValid(t, rig.database, index, "once migrate has exited")
	}
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	process := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	process.waitHealthy(t)
	release()
	ended := time.Now()
	for _, index := range small {
		awaitValidIndexWithin(t, rig.database, index, ended, time.Minute)
	}
}

// c-index-builds part (6), its last step, at B. At the store's own bound, with no transaction held
// and the small-build budget shortened to B (stalledSmallBuildsBudget), one migrate run that makes
// ib_small_d, a small table of rows, and its marked build of ib_small_d_k leaves the index valid
// when it exits: a build that waits for nothing is built in the step.
func TestIndexBuildASmallBuildWithNoTransactionHeldIsBuiltInTheStep(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, withSmallIndexBuildBudget(rig.env(indexBuildMigrations(t,
		"create table ib_small_d (k integer);\ninsert into ib_small_d select generate_series(1, 10);\n",
		markedIndexBuild("ib_small_d_k", "ib_small_d (k)")), 0), stalledSmallBuildsBudget))
	if _, valid, _ := indexState(t, rig.database, "ib_small_d_k"); !valid {
		t.Error("ib_small_d_k is not valid once its migrate run has exited; want it built in the step")
	}
}

// TestIndexBuildAStalledSmallBuildSpendsTheDefaultBudget observes the unset budget
// in the PostgreSQL session building ib_dflt_k. The configured-budget case above
// lets PostgreSQL itself cancel a build that waits on the same older snapshot.
//
//nolint:paralleltest // the index session must reach its stall before the real default times out.
func TestIndexBuildAStalledSmallBuildSpendsTheDefaultBudget(t *testing.T) {
	const budgetWitness uint32 = 34184257
	rig := newIndexBuildRig(t)
	migrateSQL(t, rig.database, fmt.Sprintf(`
		create function test_witness_index_budget() returns event_trigger language plpgsql as $$
		begin
			perform pg_advisory_lock(%d, (
				select setting::integer from pg_settings where name = 'statement_timeout'
			));
		end $$;
		create event trigger test_witness_index_budget on ddl_command_start when tag in ('CREATE INDEX')
			execute function test_witness_index_budget();
	`, budgetWitness))
	holdOlderSnapshot(t, rig.database)
	env := rig.env(indexBuildMigrations(t,
		"create table ib_dflt (k integer);\ninsert into ib_dflt select generate_series(1, 10);\n",
		markedIndexBuild("ib_dflt_k", "ib_dflt (k)")), 0)
	started := time.Now()
	migration := startReleaseCommand(t, env, "migrate")
	pid := waitForBuild(t, rig.database, "ib_dflt_k")
	testwait.Until(t, "the index build to wait for the older snapshot", func() (string, bool) {
		select {
		case <-migration.Exited:
			t.Fatalf("migrate exited before the index waited for the older snapshot:\n%s", migration.Output.String())
		default:
		}
		phase := buildPhase(t, rig.database, pid)
		return phase, phase == "waiting for old snapshots"
	})
	milliseconds := migrateRead[int64](t, rig.database, `select coalesce((
		select objid::bigint from pg_locks
		where pid = $1 and locktype = 'advisory' and classid = $2::oid and objsubid = 2 and granted
	), -1)`, pid, budgetWitness)
	const defaultBudget = 30 * time.Second
	statementTimeout := time.Duration(milliseconds) * time.Millisecond
	if statementTimeout <= 0 || statementTimeout > defaultBudget || defaultBudget-statementTimeout > time.Since(started)+time.Millisecond {
		t.Errorf("the stalled build has statement_timeout=%v, want the remainder of its 30s budget", statementTimeout)
	}
	t.Logf("the stalled build applies statement_timeout=%v", statementTimeout)
	if !migrateRead[bool](t, rig.database, `select pg_cancel_backend($1)`, pid) {
		t.Fatalf("the stalled index build's backend %d did not accept cancellation", pid)
	}
	migration.WaitExit(t, "migrate to record the cancelled build as owed")
	output := migration.Output.String()
	requireMigrateRan(t, migration.Cmd.ProcessState.ExitCode(), output, time.Since(started), 0, 40*time.Second)
	if !logLine("dispatch: the step's index build budget is spent; recorded the index build as owed",
		"index", "public.ib_dflt_k", "budget", "30s").in(output) {
		t.Errorf("migrate recorded no owed build of public.ib_dflt_k with the default 30s budget:\n%s", output)
	}
	requireVersionsRecorded(t, rig.database, indexBuildVersion(1), indexBuildVersion(2))
	requireNotValid(t, rig.database, "ib_dflt_k", "once migrate has exited")
}

// c-index-boot. A server whose migrate step is off starts at bound 1 on a database migrated up to
// part (1)'s marked build of ib_things_kind, with H holding an older snapshot from before its start:
// its boot records the build as owed and it answers ready on /readyz within 10 s of its start, the
// version recorded and the index not valid; once H ends, its job builds the index, valid.
//
//nolint:paralleltest // bounded by wall time, the server's readiness within 10 s of its start.
func TestIndexBuildAServerThatMigratesInItsStartServesBeforeALargeBuildEnds(t *testing.T) {
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, thingsTable), 0))
	release := holdOlderSnapshot(t, rig.database)
	env := rig.env(indexBuildMigrations(t, thingsTable, thingsKind), 1)
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	started := time.Now()
	server := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	waitReadyz(t, server)
	took := time.Since(started)
	t.Logf("the server answered ready on /readyz %s after its start", took.Round(time.Millisecond))
	if took > 10*time.Second {
		t.Errorf("the server answered ready on /readyz %s after its start; want within 10s", took.Round(time.Millisecond))
	}
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2))
	requireNotValid(t, rig.database, "ib_things_kind", "once the server is ready")
	release()
	server.awaitLoggedLine(t, logLine(owedIndexBuildingLine, "index", "public.ib_things_kind"))
	awaitValidIndex(t, rig.database, "ib_things_kind")
}
