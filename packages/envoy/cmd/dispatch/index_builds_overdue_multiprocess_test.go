//go:build multiprocess

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const readMarkerIndex = "ib_read_marker_k"

func declareReadMarker(t *testing.T, database *store.Store) {
	t.Helper()
	migrateSQL(t, database, `create table ib_read_marker (k integer)`)
	migrateSQL(t, database, `insert into index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
		values (9223372036854775807, 'public', 'ib_read_marker', $1, false, now() - interval '1 day')`, readMarkerIndex)
}

func overdueLineOf(index string) lineWant {
	return logLine(indexBuildOverdueLine, "index", "public."+index).at("ERROR")
}

func overdueReads(t *testing.T, process *dispatchProcess, reads int) [][]dispatchlog.Line {
	t.Helper()
	marker := overdueLineOf(readMarkerIndex)
	before := len(process.linesMatching(marker))
	lines := testwait.Until(t, fmt.Sprintf("%d reads of the overdue check", reads), func() (withOutput[[]dispatchlog.Line], bool) {
		lines := process.linesMatching(logLine(indexBuildOverdueLine).at("ERROR"))
		return readWith(lines, process.Output), len(linesHolding(lines, marker)) >= before+reads+1
	})
	var split [][]dispatchlog.Line
	markers := 0
	for _, line := range lines.read {
		if marker.holds(line) {
			markers++
			if markers > before && markers <= before+reads {
				split = append(split, []dispatchlog.Line{})
			}
			continue
		}
		if markers > before && markers <= before+reads {
			split[len(split)-1] = append(split[len(split)-1], line)
		}
	}
	return split
}

func linesHolding(lines []dispatchlog.Line, want lineWant) []dispatchlog.Line {
	var holding []dispatchlog.Line
	for _, line := range lines {
		if want.holds(line) {
			holding = append(holding, line)
		}
	}
	return holding
}

func requireOverdueAtEachRead(t *testing.T, reads [][]dispatchlog.Line, index string, attrs ...string) []dispatchlog.Line {
	t.Helper()
	want := overdueLineOf(index).with(attrs...)
	var each []dispatchlog.Line
	for i, read := range reads {
		lines := linesHolding(read, overdueLineOf(index))
		if len(lines) != 1 || !want.holds(lines[0]) {
			t.Errorf("read %d of the overdue check wrote %q for %s; want exactly one line of %s", i+1, rawLines(lines), index, want)
			continue
		}
		each = append(each, lines[0])
	}
	return each
}

func requireNoOverdue(t *testing.T, reads [][]dispatchlog.Line, index, when string) {
	t.Helper()
	for i, read := range reads {
		if lines := linesHolding(read, overdueLineOf(index)); len(lines) != 0 {
			t.Errorf("%s, read %d of the overdue check wrote %q; want no line of %s", when, i+1, rawLines(lines), index)
		}
	}
}

func awaitOwedLongerThan(t *testing.T, database *store.Store, version int64, after time.Duration) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("version %d recorded more than %s ago", version, after), func() bool {
		return migrateRead[bool](t, database, `select now() - applied_at > $2::interval from schema_migrations where version = $1`, version, after.String())
	})
}

// With ib_owed_k owed at bound 1 for longer than
// DISPATCH_TEST_INDEX_BUILD_OVERDUE's second, a process that runs no build job writes the overdue
// line of ib_owed_k, not building, exactly once at each of two successive reads of its overdue
// check, two seconds apart, and builds nothing; the reads are told apart by the read marker
// (declareReadMarker). The read interval's default, platform.IndexBuildOverdueEvery, is an hour, and
// dispatchd-test settings gives that default for DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY. The
// subtest alert filters holds the deployment's overdue filter to the overdue line.
func TestIndexBuildAProcessThatRunsNoBuildJobWritesTheOverdueLine(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	env := rig.env(indexBuildMigrations(t,
		"create table ib_owed_t (k integer);\ninsert into ib_owed_t select generate_series(1, 10);\n",
		markedIndexBuild("ib_owed_k", "ib_owed_t (k)")), 1)
	rig.mustMigrate(t, env)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2))
	declareReadMarker(t, rig.database)
	awaitOwedLongerThan(t, rig.database, indexBuildVersion(2), time.Second)
	env["DISPATCH_TEST_INDEX_BUILD_OVERDUE"] = "1s"
	env["DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY"] = "2s"
	env["DISPATCH_ROLES"] = "api"
	process := startDispatchProcessWith(t, rig.url, dispatchOptions{
		Env: env, Without: []string{indexBuildJobOffSetting}, SigningKey: multiprocessSigningKey,
	})
	process.waitHealthy(t)
	lines := requireOverdueAtEachRead(t, overdueReads(t, process, 2), "ib_owed_k", "table", "public.ib_owed_t", "building", "false")
	for _, line := range lines {
		t.Log(line.Raw)
	}
	if built := process.linesMatching(logLine(owedIndexBuildingLine)); len(built) != 0 {
		t.Errorf("a process that runs no build job logged %q; want no build", rawLines(built))
	}
	if platform.IndexBuildOverdueEvery != time.Hour {
		t.Errorf("platform.IndexBuildOverdueEvery is %s; want the read interval's default, 1h", platform.IndexBuildOverdueEvery)
	}
	code, out, errOut := runReleaseCommand(t, nil, "settings")
	if code != 0 {
		t.Fatalf("dispatchd-test settings exited %d:\n%s%s", code, out, errOut)
	}
	var table struct{ Settings []settingEntry }
	if err := json.Unmarshal([]byte(out), &table); err != nil {
		t.Fatalf("read dispatchd-test settings: %v\n%s", err, out)
	}
	var row *settingEntry
	for i := range table.Settings {
		if table.Settings[i].Name == "DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY" {
			row = &table.Settings[i]
		}
	}
	if row == nil || row.Default == nil {
		t.Fatalf("dispatchd-test settings gives no default for DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY: %+v", row)
	}
	t.Logf("dispatchd-test settings: %s, default %s: %s", row.Name, *row.Default, row.Description)
	if every, err := time.ParseDuration(strings.Trim(*row.Default, "`")); err != nil || every != time.Hour {
		t.Errorf("dispatchd-test settings gives DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY the default %s; want 1h", *row.Default)
	}
	if len(lines) > 0 {
		checkAlertFilters(t, lines[0].Raw, "overdue")
	}
}

// A step-on process runs its overdue check while it waits for the release prerequisites
// (openDatabase). At bound 1, migrate records the marked build of ib_wait_k on ib_wait_t, a table
// of rows, as owed; the test then deletes the record of a middle migration of the embedded set
// (removeMiddleMigration), so the process's prerequisites never pass, and starts a step-on process
// once that build's version was recorded more than DISPATCH_TEST_INDEX_BUILD_OVERDUE's second ago.
// The process writes the overdue line of ib_wait_k, not building, at each of two reads of its check,
// and afterwards /readyz still names that migration missing and no server process is registered.
// A process that starts the check only once it serves writes none and fails this test, which is its
// control.
func TestIndexBuildAStepOnProcessWritesTheOverdueLineWhileItWaitsForItsPrerequisites(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	env := rig.env(indexBuildMigrations(t,
		"create table ib_wait_t (k integer);\ninsert into ib_wait_t select generate_series(1, 10);\n",
		markedIndexBuild("ib_wait_k", "ib_wait_t (k)")), 1)
	rig.mustMigrate(t, env)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2))
	missing := removeMiddleMigration(t, rig.database)
	awaitOwedLongerThan(t, rig.database, indexBuildVersion(2), time.Second)
	env["DISPATCH_TEST_INDEX_BUILD_OVERDUE"] = "1s"
	env["DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY"] = "1s"
	options := jobProcessEnv(env)
	options.WithoutStep, options.WebDist = true, env["DISPATCH_WEB_DIST"]
	process := startDispatchProcessWith(t, rig.url, options)
	waitReadyz(t, process, missing)
	for _, line := range awaitOverdueReads(t, process, "public.ib_wait_k", 2, "table", "public.ib_wait_t", "building", "false") {
		t.Log(line.Raw)
	}
	waitReadyz(t, process, missing)
	if registered := migrateRead[int](t, rig.database, `select count(*) from server_processes`); registered != 0 {
		t.Errorf("the step-on process registered %d server processes while /readyz named %s missing; want none before its prerequisites pass", registered, missing)
	}
}

// At bound 1 with the overdue bound and the read interval at a second. (1) While H holds an older snapshot, migrate of a later build, whose last extra
// migration is the marked build of ib_decl_k on ib_decl_t, a table of rows, records it owed and
// declares it. E, a job process of an earlier build, whose extra migrations lack that build,
// writes the overdue line of ib_decl_k, not building, exactly once at each of two successive reads
// and starts no build of it, its job building its own set alone. Once H ends, a job process of the
// later build builds the index; E's next read writes no line of it, the declaration stays, and the
// test stops that process, so no job of the later build builds the index again. (2) With no
// process of the later build running, the test drops the index: E's next read writes the overdue
// line again. (3) The test builds the index again with the marked migration's own statement; a
// process of a still later build, which retires the index (DISPATCH_TEST_RETIRED_INDEXES) and runs
// no job, serves, drops it as it drops a retired index and deletes its declaration
// (store.RetireIndexes); E writes no line of it over its next two reads. The read marker
// (declareReadMarker) tells E's reads apart. The control of (3) is a retirement that keeps
// the row of the index it drops, after which E writes the line.
//
//nolint:paralleltest // bounded by wall time, the overdue check's reads a second apart.
func TestIndexBuildAnEarlierBuildReportsAnIndexOnlyALaterBuildDeclared(t *testing.T) {
	rig := newIndexBuildRig(t)
	table := "create table ib_decl_t (k integer);\ninsert into ib_decl_t select generate_series(1, 10);\n"
	settings := func(env map[string]string) map[string]string {
		env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
		env["DISPATCH_TEST_INDEX_BUILD_OVERDUE"] = "1s"
		env["DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY"] = "1s"
		return env
	}
	earlier := settings(rig.env(indexBuildMigrations(t, table), 1))
	later := settings(rig.env(indexBuildMigrations(t, table, markedIndexBuild("ib_decl_k", "ib_decl_t (k)")), 1))
	rig.mustMigrate(t, earlier)
	declareReadMarker(t, rig.database)
	release := holdOlderSnapshot(t, rig.database)
	rig.mustMigrate(t, later)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2))
	declared := func() bool {
		return migrateRead[bool](t, rig.database, `select exists (select from index_build_declarations where schema = 'public' and index_name = 'ib_decl_k')`)
	}
	if !declared() {
		t.Fatal("index_build_declarations holds no row of ib_decl_k once the later build's migrate has recorded it")
	}
	awaitOwedLongerThan(t, rig.database, indexBuildVersion(2), time.Second)
	_, natsURL := multiprocessNATS(t)
	start := func(options dispatchOptions) *dispatchProcess {
		options.NATSURL, options.SkipProvision = natsURL, true
		process := startDispatchProcessWith(t, rig.url, options)
		process.waitHealthy(t)
		return process
	}
	e := start(jobProcessEnv(earlier))

	for _, line := range requireOverdueAtEachRead(t, overdueReads(t, e, 2), "ib_decl_k", "table", "public.ib_decl_t", "building", "false") {
		t.Log(line.Raw)
	}
	if lines := e.linesMatching(logLine(owedIndexBuildingLine, "index", "public.ib_decl_k")); len(lines) != 0 {
		t.Errorf("the earlier build's process logged %q; want no build of ib_decl_k, which its set lacks", rawLines(lines))
	}
	release()
	l := start(jobProcessEnv(later))
	awaitValidIndex(t, rig.database, "ib_decl_k")
	l.awaitLoggedLine(t, logLine(owedIndexBuildingLine, "index", "public.ib_decl_k"))
	requireNoOverdue(t, overdueReads(t, e, 1), "ib_decl_k", "once the later build's process built the index")
	if !declared() {
		t.Error("the declaration of ib_decl_k is gone once its index is valid; want it kept")
	}
	l.Terminate(t)
	l.WaitExit(t, "SIGTERM")

	migrateSQL(t, rig.database, `drop index ib_decl_k`)
	requireOverdueAtEachRead(t, overdueReads(t, e, 1), "ib_decl_k", "table", "public.ib_decl_t")

	migrateSQL(t, rig.database, `create index concurrently if not exists ib_decl_k on ib_decl_t (k)`)
	if _, valid, _ := indexState(t, rig.database, "ib_decl_k"); !valid {
		t.Fatal("ib_decl_k built by hand is not valid")
	}
	still := maps.Clone(later)
	still["DISPATCH_TEST_RETIRED_INDEXES"] = "public.ib_decl_t.ib_decl_k"
	s := start(noJobProcessEnv(still))
	s.awaitLoggedLine(t, logLine("dispatch: dropped a retired index", "index", "public.ib_decl_k"))
	s.awaitLoggedLine(t, logLine("dispatch: retired the indexes this release no longer reads"))
	if declared() {
		t.Error("index_build_declarations still holds ib_decl_k once the still later build's process retired it; want the row deleted")
	}
	if _, _, found := indexState(t, rig.database, "ib_decl_k"); found {
		t.Error("ib_decl_k stands once the still later build's process retired it; want it dropped")
	}
	requireNoOverdue(t, overdueReads(t, e, 2), "ib_decl_k", "once the still later build's process retired the index and deleted its declaration")
}
