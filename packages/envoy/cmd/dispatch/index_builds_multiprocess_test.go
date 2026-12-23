//go:build multiprocess

// The owed index build across processes: envoy-dispatch migrate runs and serving processes of
// Dispatch, each a real process on one database cloned for its test, beside sessions of the test's
// own that hold the transaction or the lock a row is about. A test's extra migrations
// (DISPATCH_TEST_MIGRATIONS) make its tables and its marked builds, and every name a test makes
// begins with ib_.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// firstIndexBuildVersion is the version of a test's first extra migration (indexBuildMigrations),
// above every version of the embedded set.
const firstIndexBuildVersion = 29991231000001

// thingsTable makes ib_things, 1,000 rows of an id and a kind, and ib_things_other, a plain index
// of its id that no marked build declares, as a migration that makes and fills a table writes them.
const thingsTable = `create table ib_things (id integer, kind integer);
insert into ib_things select i, i % 7 from generate_series(1, 1000) i;
create index ib_things_other on ib_things (id);
`

// thingsKind is the marked build of ib_things_kind on ib_things.
var thingsKind = markedIndexBuild("ib_things_kind", "ib_things (kind)")

// largeBuildOwedLine is the line the step logs where it records a marked build of a table above the
// store's bound as owed.
const largeBuildOwedLine = "dispatch: recorded an index build on a large table as owed; the background job builds it"

// indexBuildMigrations writes statements as a test's extra migrations into a directory of the
// test's own, one file each, numbered from firstIndexBuildVersion in their order, and answers the
// directory, for DISPATCH_TEST_MIGRATIONS. A statement that begins with pgmigrate's marker is a
// marked migration. A test whose marked build names a table of rows applies the migration that
// makes the table in a migrate run of its own, then writes the directory again with the marked
// build after it, so its database is migrated up to the marked migration.
func indexBuildMigrations(t *testing.T, statements ...string) string {
	t.Helper()
	files := make(map[string]string, len(statements))
	for i, statement := range statements {
		files[fmt.Sprintf("%d_ib_%d.up.sql", firstIndexBuildVersion+i, i+1)] = statement
	}
	return extraMigrations(t, files)
}

// indexBuildVersion is the version indexBuildMigrations gives its nth statement, counted from 1.
func indexBuildVersion(n int) int64 { return int64(firstIndexBuildVersion + n - 1) }

// indexBuildRig is a test's database and what its migrate runs and its processes share:
// migrateEnv's settings, among them one web build, which a step-on process serves as migrate
// published it, and the test hooks the test settings need.
type indexBuildRig struct {
	database *store.Store
	url      string
	base     map[string]string
}

// newIndexBuildRig clones a database for the test (storetest.Open), whose search indexes the
// template built, so that no boot of the test builds one behind the transaction a row holds open.
func newIndexBuildRig(t *testing.T) indexBuildRig {
	t.Helper()
	database := storetest.Open(t)
	requireBootSearchIndexesReady(t, database, true, "on the test's clone")
	url := databaseURLOf(t, database)
	base := migrateEnv(t, url)
	base["DISPATCH_TEST_HOOKS"] = "1"
	if nc := os.Getenv("IBK_NC"); nc != "" {
		base["IBK_NC"] = nc
	}
	return indexBuildRig{database: database, url: url, base: base}
}

// env is the rig's settings with the extra migrations of dir and the size bound at bound bytes
// (DISPATCH_TEST_LARGE_TABLE_BYTES), the store's own where bound is 0.
func (r indexBuildRig) env(dir string, bound int64) map[string]string {
	env := maps.Clone(r.base)
	env["DISPATCH_TEST_MIGRATIONS"] = dir
	if bound > 0 {
		env["DISPATCH_TEST_LARGE_TABLE_BYTES"] = fmt.Sprint(bound)
	}
	return env
}

// migrate runs envoy-dispatch migrate with env, as migrate_test.go runs it, and answers its exit
// code, its whole output and how long it ran from its start to its exit.
func (r indexBuildRig) migrate(t *testing.T, env map[string]string) (int, string, time.Duration) {
	t.Helper()
	cmd := releaseCommand(t, env, "migrate")
	var output strings.Builder
	cmd.Stdout, cmd.Stderr = &output, &output
	started := time.Now()
	err := cmd.Run()
	took := time.Since(started)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, output.String(), took
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode(), output.String(), took
	}
	t.Fatalf("run migrate: %v\n%s", err, output.String())
	return -1, "", took
}

// mustMigrate is migrate that fails the test unless it exits 0.
func (r indexBuildRig) mustMigrate(t *testing.T, env map[string]string) {
	t.Helper()
	if code, output, took := r.migrate(t, env); code != 0 {
		t.Fatalf("migrate exited %d after %s, want 0:\n%s", code, took, output)
	}
}

// requireMigrateRan logs a migrate run's output and fails t at once unless it exited 0, and, going
// on, unless it ran at least least and at most most.
func requireMigrateRan(t *testing.T, code int, output string, took, least, most time.Duration) {
	t.Helper()
	t.Logf("migrate exited %d after %s:\n%s", code, took.Round(time.Millisecond), output)
	if code != 0 {
		t.Fatalf("migrate exited %d after %s; want 0", code, took.Round(time.Millisecond))
	}
	if took < least || took > most {
		t.Errorf("migrate exited after %s; want at least %s and at most %s after its start", took.Round(time.Millisecond), least, most)
	}
}

// jobProcessEnv is the options of a process of env that runs the owed index build job. Every
// process of a test signs with multiprocessSigningKey, since a process whose key no live process
// shares is refused registration.
func jobProcessEnv(env map[string]string) dispatchOptions {
	return dispatchOptions{Env: env, Without: []string{indexBuildJobOffSetting}, SigningKey: multiprocessSigningKey}
}

// noJobProcessEnv is the options of a process of env that runs no owed index build job
// (DISPATCH_TEST_INDEX_BUILD_JOB_OFF=1).
func noJobProcessEnv(env map[string]string) dispatchOptions {
	off := maps.Clone(env)
	off[indexBuildJobOffSetting] = "1"
	return dispatchOptions{Env: off, SigningKey: multiprocessSigningKey}
}

// stepOnProcessEnv is jobProcessEnv for a process whose migrate step is on, which runs no
// migration and serves once migrate has done the release's work.
func stepOnProcessEnv(env map[string]string) dispatchOptions {
	on := maps.Clone(env)
	on["DISPATCH_MIGRATE_STEP"] = "on"
	return jobProcessEnv(on)
}

// holdOlderSnapshot holds, on a session of the test's own until release or the test's end, a
// repeatable read transaction whose snapshot it takes by reading the one row of ib_anchor, which it
// makes where it is absent. That snapshot is older than any build the test starts after it, and
// has read no row of a table a build of the test touches, so a concurrent build waits for it in its
// last phase and cannot finish, while the transaction holds no lock a migration of those tables
// waits for.
func holdOlderSnapshot(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `create table if not exists ib_anchor (k integer);
		insert into ib_anchor select 1 where not exists (select from ib_anchor)`); err != nil {
		t.Fatalf("make ib_anchor: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the older snapshot's holder: %v", err)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		conn.Close(context.Background())
		t.Fatalf("begin the older snapshot's transaction: %v", err)
	}
	var k int
	if err := tx.QueryRow(ctx, "select k from ib_anchor").Scan(&k); err != nil {
		conn.Close(context.Background())
		t.Fatalf("take the older snapshot: %v", err)
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		_ = tx.Rollback(context.Background())
		conn.Close(context.Background())
	}
	t.Cleanup(release)
	return release
}

// holdGivenBackLock opens, on a session of the test's own, a transaction that sets savepoint a and
// then reads a row of table, so it holds table in access share mode, and answers that session's
// pid. givesBack rolls back to the savepoint, which gives the lock back and leaves the transaction
// open; release ends the transaction and the session, as the test's end does.
func holdGivenBackLock(t *testing.T, database *store.Store, table string) (pid uint32, givesBack, release func()) {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the holder of %s: %v", table, err)
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		conn.Close(context.Background())
	}
	t.Cleanup(release)
	for _, statement := range []string{"begin", "savepoint a", "select from " + table + " limit 1"} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s on the holder of %s: %v", statement, table, err)
		}
	}
	givesBack = func() {
		t.Helper()
		if _, err := conn.Exec(ctx, "rollback to savepoint a"); err != nil {
			t.Fatalf("give the lock on %s back: %v", table, err)
		}
	}
	return conn.PgConn().PID(), givesBack, release
}

// holdABuildOf holds table in row exclusive mode (holdWriterLock) and starts, on another session of
// the test's own, a concurrent build of <table>_held, a plain index of its k, which waits for that
// writer until the test's end: a build of table in progress, which pg_stat_progress_create_index
// lists.
func holdABuildOf(t *testing.T, database *store.Store, table string) {
	t.Helper()
	holdWriterLock(t, database, table)
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the build of %s_held: %v", table, err)
	}
	pid := conn.PgConn().PID()
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(context.Background(), "create index concurrently "+table+"_held on "+table+" (k)")
		done <- err
	}()
	t.Cleanup(func() {
		if _, err := database.Pool.Exec(context.Background(), "select pg_cancel_backend($1)", pid); err != nil {
			t.Errorf("cancel the build of %s_held: %v", table, err)
		}
		testwait.Receive(t, "the cancelled build of "+table+"_held to return", done)
		conn.Close(context.Background())
	})
	waitForBuild(t, database, table+"_held")
}

// buildsOf is the pid of each backend that pg_stat_progress_create_index lists building the index
// public.index in the database, in order.
func buildsOf(t *testing.T, database *store.Store, index string) []int32 {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `select pid from pg_stat_progress_create_index
		where index_relid = to_regclass($1) and datid = (select oid from pg_database where datname = current_database())
		order by pid`, "public."+index)
	if err != nil {
		t.Fatalf("read the builds of %s: %v", index, err)
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the builds of %s: %v", index, err)
	}
	return pids
}

// waitForBuild waits until pg_stat_progress_create_index lists a build of the index public.index in
// the database, and answers its backend's pid.
func waitForBuild(t *testing.T, database *store.Store, index string) int32 {
	t.Helper()
	return testwait.Until(t, "a build of public."+index+" in progress", func() (int32, bool) {
		builds := buildsOf(t, database, index)
		if len(builds) == 0 {
			return 0, false
		}
		return builds[0], true
	})
}

// requireBuilds fails t unless pid's is the one build of the index public.index in progress.
func requireBuilds(t *testing.T, database *store.Store, index string, pid int32, when string) {
	t.Helper()
	if builds := buildsOf(t, database, index); len(builds) != 1 || builds[0] != pid {
		t.Errorf("%s, pg_stat_progress_create_index lists the builds %v of %s; want pid %d's alone", when, builds, index, pid)
	}
}

// buildPhase is the phase pg_stat_progress_create_index gives the build of backend pid, empty where
// it lists none.
func buildPhase(t *testing.T, database *store.Store, pid int32) string {
	t.Helper()
	return migrateRead[string](t, database, `select coalesce((select phase from pg_stat_progress_create_index where pid = $1), '')`, pid)
}

// requireBuiltByTheJob fails t unless backend pid carries the owed index build's application_name
// (store.IndexBuildApplication), as the job's one session does.
func requireBuiltByTheJob(t *testing.T, database *store.Store, pid int32) {
	t.Helper()
	if application := migrateRead[string](t, database, `select coalesce((select application_name from pg_stat_activity where pid = $1), '')`, pid); application != store.IndexBuildApplication {
		t.Errorf("the build's backend %d carries application_name %q; want the job's %q", pid, application, store.IndexBuildApplication)
	}
}

// requireNotValid fails t where the index public.name stands valid.
func requireNotValid(t *testing.T, database *store.Store, name, when string) {
	t.Helper()
	if _, valid, _ := indexState(t, database, name); valid {
		t.Errorf("%s, %s is valid; want it owed and not valid", when, name)
	}
}

// awaitValidIndexWithin is awaitValidIndex, failing t where the index turned valid more than
// within after since.
func awaitValidIndexWithin(t *testing.T, database *store.Store, name string, since time.Time, within time.Duration) uint32 {
	t.Helper()
	oid := awaitValidIndex(t, database, name)
	if took := time.Since(since); took > within {
		t.Errorf("%s turned valid %s after the transaction ended; want within %s", name, took.Round(time.Millisecond), within)
	}
	return oid
}

// readMarkerIndex is an index no build of a test owes and none builds, which a test declares as an
// earlier release declares a marked build (declareReadMarker). Every read of a process's overdue
// check reports it last: a process's own set comes before the declarations, and its version is
// above every other declaration's. So its lines mark where each read ends.
const readMarkerIndex = "ib_read_marker_k"

// declareReadMarker makes ib_read_marker and declares readMarkerIndex on it, owed for a day.
func declareReadMarker(t *testing.T, database *store.Store) {
	t.Helper()
	migrateSQL(t, database, `create table ib_read_marker (k integer)`)
	migrateSQL(t, database, `insert into index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
		values (9223372036854775807, 'public', 'ib_read_marker', $1, false, now() - interval '1 day')`, readMarkerIndex)
}

// overdueReads waits until process has written reads+1 overdue lines of the read marker after the
// call (declareReadMarker), and answers the overdue lines of each of the first reads of the overdue
// check that began after the call, the marker's left out: the lines after one marker line up to
// the next.
func overdueReads(t *testing.T, process *dispatchProcess, reads int) [][]string {
	t.Helper()
	overdue := `level=ERROR msg="` + indexBuildOverdueLine + `"`
	marker := " index=public." + readMarkerIndex + " "
	before := len(process.logLines(overdue, marker))
	lines := testwait.Until(t, fmt.Sprintf("%d reads of the overdue check", reads), func() (withOutput[[]string], bool) {
		lines := process.logLines(overdue)
		return readWith(lines, process.Output), len(linesHolding(lines, marker)) >= before+reads+1
	})
	var split [][]string
	markers := 0
	for _, line := range lines.read {
		if strings.Contains(line, marker) {
			markers++
			if markers > before && markers <= before+reads {
				split = append(split, []string{})
			}
			continue
		}
		if markers > before && markers <= before+reads {
			split[len(split)-1] = append(split[len(split)-1], line)
		}
	}
	return split
}

// linesHolding is each of lines that holds part.
func linesHolding(lines []string, part string) []string {
	var holding []string
	for _, line := range lines {
		if strings.Contains(line, part) {
			holding = append(holding, line)
		}
	}
	return holding
}

// requireOverdueAtEachRead fails t unless each of reads (overdueReads) holds exactly one overdue line
// of the index public.index, holding each of parts, and answers those lines.
func requireOverdueAtEachRead(t *testing.T, reads [][]string, index string, parts ...string) []string {
	t.Helper()
	var each []string
	for i, read := range reads {
		lines := linesHolding(read, " index=public."+index+" ")
		if len(lines) != 1 || !holdsAll(lines[0], parts...) {
			t.Errorf("read %d of the overdue check wrote %q for %s; want exactly one line holding %q", i+1, lines, index, parts)
			continue
		}
		each = append(each, lines[0])
	}
	return each
}

// requireNoOverdue fails t where a read of reads (overdueReads) wrote an overdue line of the index
// public.index.
func requireNoOverdue(t *testing.T, reads [][]string, index, when string) {
	t.Helper()
	for i, read := range reads {
		if lines := linesHolding(read, " index=public."+index+" "); len(lines) != 0 {
			t.Errorf("%s, read %d of the overdue check wrote %q; want no line of %s", when, i+1, lines, index)
		}
	}
}

// awaitOwedLongerThan waits until the database's clock has passed after since version was recorded.
func awaitOwedLongerThan(t *testing.T, database *store.Store, version int64, after time.Duration) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("version %d recorded more than %s ago", version, after), func() bool {
		return migrateRead[bool](t, database, `select now() - applied_at > $2::interval from schema_migrations where version = $1`, version, after.String())
	})
}

// alertFiltersVariable holds, as JSON, the filters of the deployment's two alert policies of the owed
// index build and the overdue policy's auto-close, with the commit of theorem-labs/agent-infra they
// were read at: {"commit", "failed", "overdue", "overdue_auto_close"}. The test reads the filters
// from its value, never from a path, so the test's environment names the filters a result of it
// read.
const alertFiltersVariable = "DISPATCH_TEST_ALERT_FILTERS"

// alertFilters is alertFiltersVariable's value.
type alertFilters struct {
	Commit           string `json:"commit"`
	Failed           string `json:"failed"`
	Overdue          string `json:"overdue"`
	OverdueAutoClose string `json:"overdue_auto_close"`
}

// checkAlertFilters runs the subtest alert filters of line, a line the server wrote: where
// alertFiltersVariable is set, the filter that selects names, failed or overdue, selects both
// entries Cloud Logging makes of line (alertFilterSelects), the other filter neither, and the
// overdue policy's auto-close is longer than the overdue check's read interval
// (api.IndexBuildOverdueEvery), so the alert of an index still owed stays open between two reads.
// Without the variable it skips, naming it.
func checkAlertFilters(t *testing.T, line, selects string) {
	t.Helper()
	t.Run("alert filters", func(t *testing.T) {
		raw := os.Getenv(alertFiltersVariable)
		if raw == "" {
			t.Skipf("%s is unset, so no filter of the deployment's is read", alertFiltersVariable)
		}
		var filters alertFilters
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&filters); err != nil {
			t.Fatalf("read %s: %v", alertFiltersVariable, err)
		}
		if filters.Commit == "" || filters.Failed == "" || filters.Overdue == "" || filters.OverdueAutoClose == "" {
			t.Fatalf("%s names no commit, failed filter, overdue filter or overdue auto-close: %+v", alertFiltersVariable, filters)
		}
		t.Logf("the filters of theorem-labs/agent-infra at %s", filters.Commit)
		autoClose, err := time.ParseDuration(filters.OverdueAutoClose)
		if err != nil {
			t.Fatalf("read the overdue policy's auto-close %q: %v", filters.OverdueAutoClose, err)
		}
		if autoClose <= api.IndexBuildOverdueEvery {
			t.Errorf("the overdue policy closes %s after a line; want longer than the overdue check's read interval, %s", autoClose, api.IndexBuildOverdueEvery)
		}
		for _, policy := range []struct{ name, filter string }{{"failed", filters.Failed}, {"overdue", filters.Overdue}} {
			text, structured, err := alertFilterSelects(policy.filter, line)
			if err != nil {
				t.Fatalf("the %s filter: %v", policy.name, err)
			}
			if want := policy.name == selects; text != want || structured != want {
				t.Errorf("the %s filter selects the line's text entry %t and its structured entry %t; want %t and %t\nfilter: %s\nline: %s",
					policy.name, text, structured, want, want, policy.filter, line)
			}
		}
	})
}

// c-index-builds part (1). On a database migrated up to the marked build of ib_things_kind on
// ib_things, a table of 1,000 rows, while H, a session of the test's own, holds an older snapshot
// (holdOlderSnapshot), migrate at bound 1 records the build as owed and exits 0 within 10 s of its
// start; a step-on server of the same settings then answers ready on /readyz while its job's build
// of the index waits for H, so the catalog reads the index not valid.
func TestIndexBuildMigrateRecordsALargeBuildAndTheServerIsReadyBeforeItEnds(t *testing.T) {
	// Not parallel: bounded by wall time, migrate's exit within 10 s of its start.
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, thingsTable), 0))
	holdOlderSnapshot(t, rig.database)
	env := rig.env(indexBuildMigrations(t, thingsTable, thingsKind), 1)
	code, output, took := rig.migrate(t, env)
	requireMigrateRan(t, code, output, took, 0, 10*time.Second)
	if !holdsAll(output, `msg="`+largeBuildOwedLine+`"`, " index=public.ib_things_kind ") {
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
	p2.awaitLog(t, `msg="`+owedIndexBuildWaitsLine+`"`, "another session holds the owed index build's advisory lock")
	t.Log(p2.logLines(`msg="` + owedIndexBuildWaitsLine + `"`)[0])
	requireBuilds(t, rig.database, "ib_things_kind", pid, "once P2 has found the job's key held")
	release()
	awaitValidIndexWithin(t, rig.database, "ib_things_kind", time.Now(), time.Minute)
	if lines := p2.logLines(`msg="`+owedIndexBuildingLine+`"`, " index=public.ib_things_kind "); len(lines) != 0 {
		t.Errorf("P2 logged %q; want no second build of ib_things_kind", lines)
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
	failed := []string{"level=ERROR", " index=public.ib_dupes_k ", " sqlstate=23505 "}
	process.awaitLog(t, failed...)
	line := process.logLines(failed...)[0]
	t.Log(line)
	if !strings.Contains(line, ` msg="`+indexBuildFailedLine+`" `) {
		t.Errorf("the process wrote %q for the failed build of ib_dupes_k; want the line %q", line, indexBuildFailedLine)
	}
	rounds := []string{`msg="` + owedIndexBuildWaitsLine + `"`, "public.ib_dupes_y_k: an index build of public.ib_dupes_y is in progress"}
	testwait.Until(t, "five rounds of the job after the failed line", func() (withOutput[int], bool) {
		output := process.Output.String()
		after := 0
		if at := strings.Index(output, line); at >= 0 {
			for later := range strings.Lines(output[at+len(line):]) {
				if holdsAll(later, rounds...) {
					after++
				}
			}
		}
		return readWith(after, process.Output), after >= 5
	})
	if lines := process.logLines(failed...); len(lines) != 1 {
		t.Errorf("after five more rounds the process holds %d failed lines of ib_dupes_k; want one: %q", len(lines), lines)
	}
	if lines := process.logLines(`msg="`+owedIndexBuildingLine+`"`, " index=public.ib_dupes_k "); len(lines) != 1 {
		t.Errorf("after five more rounds the process logged %q; want one build of ib_dupes_k", lines)
	}
	if _, _, found := indexState(t, rig.database, "ib_dupes_k"); found {
		t.Error("ib_dupes_k stands; want the failed build's INVALID index dropped")
	}
	checkAlertFilters(t, line, "failed")
}

// c-index-builds part (5). With ib_owed_k owed at bound 1 for longer than
// DISPATCH_TEST_INDEX_BUILD_OVERDUE's second, a process that runs no build job writes the overdue
// line of ib_owed_k, not building, exactly once at each of two successive reads of its overdue
// check, two seconds apart, and builds nothing; the reads are told apart by the read marker
// (declareReadMarker). The read interval's default, api.IndexBuildOverdueEvery, is an hour, and
// envoy-dispatch settings gives that default for DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY. The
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
	process := startDispatchProcessWith(t, rig.url, noJobProcessEnv(env))
	process.waitHealthy(t)
	lines := requireOverdueAtEachRead(t, overdueReads(t, process, 2), "ib_owed_k", " table=public.ib_owed_t ", " building=false")
	for _, line := range lines {
		t.Log(line)
	}
	if built := process.logLines(`msg="` + owedIndexBuildingLine + `"`); len(built) != 0 {
		t.Errorf("a process that runs no build job logged %q; want no build", built)
	}
	if api.IndexBuildOverdueEvery != time.Hour {
		t.Errorf("api.IndexBuildOverdueEvery is %s; want the read interval's default, 1h", api.IndexBuildOverdueEvery)
	}
	code, out, errOut := runReleaseCommand(t, nil, "settings")
	if code != 0 {
		t.Fatalf("envoy-dispatch settings exited %d:\n%s%s", code, out, errOut)
	}
	var table struct{ Settings []settingEntry }
	if err := json.Unmarshal([]byte(out), &table); err != nil {
		t.Fatalf("read envoy-dispatch settings: %v\n%s", err, out)
	}
	var row *settingEntry
	for i := range table.Settings {
		if table.Settings[i].Name == "DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY" {
			row = &table.Settings[i]
		}
	}
	if row == nil || row.Default == nil {
		t.Fatalf("envoy-dispatch settings gives no default for DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY: %+v", row)
	}
	t.Logf("envoy-dispatch settings: %s, default %s: %s", row.Name, *row.Default, row.Description)
	if every, err := time.ParseDuration(strings.Trim(*row.Default, "`")); err != nil || every != time.Hour {
		t.Errorf("envoy-dispatch settings gives DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY the default %s; want 1h", *row.Default)
	}
	if len(lines) > 0 {
		checkAlertFilters(t, lines[0], "overdue")
	}
}

// c-index-builds part (6). At the store's own bound, with H holding an older snapshot, one migrate
// run of three marked builds of small tables spends the step's one budget
// (store.SmallIndexBuildBudget) on the first build, which waits for H, and records all three as
// owed: it exits 0 at least 30 s and at most 60 s after its start, none valid. A job process builds
// the three within a minute of H's end; then, with no transaction held, a fourth marked build of a
// small table is valid when its migrate run exits.
func TestIndexBuildThreeStalledSmallBuildsSpendTheStepsBudget(t *testing.T) {
	// Not parallel: bounded by wall time, migrate's exit 30 s to 60 s after its start.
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
	env := rig.env(indexBuildMigrations(t, builds...), 0)
	code, output, took := rig.migrate(t, env)
	requireMigrateRan(t, code, output, took, store.SmallIndexBuildBudget, 2*store.SmallIndexBuildBudget)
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
	fourth := rig.env(indexBuildMigrations(t, append(builds,
		"create table ib_small_d (k integer);\ninsert into ib_small_d select generate_series(1, 10);\n",
		markedIndexBuild("ib_small_d_k", "ib_small_d (k)"))...), 0)
	rig.mustMigrate(t, fourth)
	if _, valid, _ := indexState(t, rig.database, "ib_small_d_k"); !valid {
		t.Error("ib_small_d_k is not valid once its migrate run has exited; want it built in the step")
	}
}

// c-index-builds part (7). On ib_things, a table of rows its migration made at the store's own
// bound, a transactional migration that runs create index without concurrently is refused at bound
// 1 before it changes anything: migrate exits non-zero naming the table, the index, the marker of a
// marked build and the superseded list, no index of the name stands, and its version is not
// recorded.
func TestIndexBuildAPlainBuildOnALargeTableIsRefused(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, thingsTable), 0))
	code, output, took := rig.migrate(t, rig.env(indexBuildMigrations(t, thingsTable, "create index ib_plain on ib_things (kind);"), 1))
	t.Logf("migrate exited %d after %s:\n%s", code, took.Round(time.Millisecond), output)
	if code == 0 {
		t.Fatal("migrate exited 0; want the plain build refused")
	}
	for _, part := range []string{"ib_things", "ib_plain", "-- pgmigrate:non-transactional", "store.SupersededMigrations"} {
		if !strings.Contains(output, part) {
			t.Errorf("migrate's refusal does not name %q", part)
		}
	}
	if _, _, found := indexState(t, rig.database, "ib_plain"); found {
		t.Error("ib_plain stands; want the plain build refused before it ran")
	}
	if recorded := migrateRead[bool](t, rig.database, `select exists (select from schema_migrations where version = $1)`, indexBuildVersion(2)); recorded {
		t.Errorf("schema_migrations records the refused migration %d", indexBuildVersion(2))
	}
}

// c-index-boot. A server whose migrate step is off starts at bound 1 on a database migrated up to
// part (1)'s marked build of ib_things_kind, with H holding an older snapshot from before its start:
// its boot records the build as owed and it answers ready on /readyz within 10 s of its start, the
// version recorded and the index not valid; once H ends, its job builds the index, valid.
func TestIndexBuildAServerThatMigratesInItsStartServesBeforeALargeBuildEnds(t *testing.T) {
	// Not parallel: bounded by wall time, the server's readiness within 10 s of its start.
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
	server.awaitLog(t, `msg="`+owedIndexBuildingLine+`"`, " index=public.ib_things_kind ")
	awaitValidIndex(t, rig.database, "ib_things_kind")
}

// c-index-give-way part (1). At bound 1, a job process builds ib_slow_p, a partial index of
// ib_slow whose predicate sleeps for each row while its build scans the table
// (ib_scan_sleep), so the scan runs for about two minutes. While it scans, migrate applies a marked
// partial build of ib_small, which holds no row and counts as small: that build waits in its last
// phase for the job's scan, which is no relation lock of its table, so the step cancels its own
// build at the budget's end and records it owed rather than cancel the job's. migrate exits 0
// 30 s to 60 s after its start with ib_small_p's version recorded and its index not valid, while
// the job's backend still builds ib_slow_p, alone. The test then replaces the job process, which
// lacks ib_small_p's migration, by one that has it: that one waits for the job's key, which the
// build's backend holds past its process, and once the scan has run past 90 s after migrate's
// start and the build has ended, builds ib_small_p; both indexes read valid.
func TestIndexBuildASmallBuildBehindTheJobsPartialBuildIsRecordedOwed(t *testing.T) {
	// Not parallel: bounded by wall time, migrate's exit 30 s to 60 s after its start while a build
	// scans for two minutes.
	rig := newIndexBuildRig(t)
	tables := `create function ib_scan_sleep(i integer) returns boolean language plpgsql immutable as $$
begin
	if exists (select from pg_stat_progress_create_index where pid = pg_backend_pid() and phase = 'building index: scanning table') then
		perform pg_sleep(0.004);
	end if;
	return true;
end $$;
create table ib_slow (id integer);
insert into ib_slow select generate_series(1, 30000);
create table ib_small (a integer, b integer);
`
	slow := "-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_slow_p on ib_slow (id) where ib_scan_sleep(id);\n"
	first := rig.env(indexBuildMigrations(t, tables, slow), 1)
	first["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	rig.mustMigrate(t, first)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(2))
	p := startDispatchProcessWith(t, rig.url, jobProcessEnv(first))
	p.waitHealthy(t)
	pid := waitForBuild(t, rig.database, "ib_slow_p")
	requireBuiltByTheJob(t, rig.database, pid)
	testwait.Until(t, "the job's build of ib_slow_p to scan ib_slow", func() (string, bool) {
		phase := buildPhase(t, rig.database, pid)
		return phase, phase == "building index: scanning table"
	})
	scanning := time.Now()
	second := rig.env(indexBuildMigrations(t, tables, slow,
		"-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_small_p on ib_small (a) where b > 0;\n"), 1)
	second["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	migrating := time.Now()
	since := migrating.Sub(scanning)
	t.Logf("migrate starts %s after the job's scan of ib_slow began", since.Round(time.Millisecond))
	if since >= 30*time.Second {
		t.Fatalf("migrate starts %s after the scan began; want less than 30s", since.Round(time.Millisecond))
	}
	code, output, took := rig.migrate(t, second)
	requireMigrateRan(t, code, output, took, store.SmallIndexBuildBudget, 2*store.SmallIndexBuildBudget)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(3))
	requireNotValid(t, rig.database, "ib_small_p", "once migrate has exited")
	requireBuilds(t, rig.database, "ib_slow_p", pid, "once migrate has exited")
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
	replaced := startDispatchProcessWith(t, rig.url, jobProcessEnv(second))
	replaced.waitHealthy(t)
	replaced.awaitLog(t, `msg="`+owedIndexBuildWaitsLine+`"`, "another session holds the owed index build's advisory lock")
	testwait.Until(t, "the job's build of ib_slow_p to end its scan", func() (string, bool) {
		phase := buildPhase(t, rig.database, pid)
		return phase, phase != "building index: scanning table"
	})
	scanned := time.Since(migrating)
	t.Logf("the job's scan of ib_slow ended %s after migrate's start", scanned.Round(time.Millisecond))
	if scanned <= 90*time.Second {
		t.Errorf("the scan of ib_slow ended %s after migrate's start; want more than 90s", scanned.Round(time.Millisecond))
	}
	awaitValidIndex(t, rig.database, "ib_slow_p")
	replaced.awaitLog(t, `msg="`+owedIndexBuildingLine+`"`, " index=public.ib_small_p ")
	awaitValidIndex(t, rig.database, "ib_small_p")
}

// c-index-give-way part (2). At bound 1, with ib_things_kind owed and an INVALID index of its name
// on ib_things (leaveAnInvalidIndex), a session of the test's own opens a transaction, sets a
// savepoint and reads ib_things (holdGivenBackLock). A job process's drop of the leftover waits on
// that transaction's virtualxid, holding ib_things in share update exclusive mode on the job's
// session (store.IndexBuildApplication), both read in pg_locks. The transaction then gives its lock
// back with rollback to savepoint and stays open, so the drop alone holds a lock on ib_things, and
// migrate applies a transactional migration that adds a nullable column to ib_things: it exits 0
// within the runner's lock retry budget (pgmigrate.LockTimeoutRetryBudget) with the migration
// recorded while the transaction is still open, since its watch cancels the job's drop. Once the
// transaction ends, the job drops the leftover at a later round and builds the index, valid.
func TestIndexBuildTheJobsDropGivesWayToAMigrationOfItsTable(t *testing.T) {
	t.Parallel()
	rig := newIndexBuildRig(t)
	rig.mustMigrate(t, rig.env(indexBuildMigrations(t, thingsTable), 0))
	env := rig.env(indexBuildMigrations(t, thingsTable, thingsKind), 1)
	rig.mustMigrate(t, env)
	leftover := leaveAnInvalidIndex(t, rig.database, "ib_things_kind", "create index concurrently ib_things_kind on ib_things (kind)")
	holder, givesBack, release := holdGivenBackLock(t, rig.database, "ib_things")
	env["DISPATCH_TEST_INDEX_BUILD_RETRY"] = "200ms"
	process := startDispatchProcessWith(t, rig.url, jobProcessEnv(env))
	process.waitHealthy(t)
	drop := testwait.Until(t, "the job's drop of ib_things_kind to wait on the holder's virtualxid, holding ib_things", func() (int32, bool) {
		var pid int32
		err := rig.database.Pool.QueryRow(testwait.Context(t), `select w.pid from pg_locks w
			where w.locktype = 'virtualxid' and not w.granted
			  and w.virtualxid = (select h.virtualxid from pg_locks h where h.pid = $1 and h.locktype = 'virtualxid' and h.granted)
			  and exists (select from pg_locks s where s.pid = w.pid and s.locktype = 'relation' and s.granted
				and s.relation = 'public.ib_things'::regclass and s.mode = 'ShareUpdateExclusiveLock')`, holder).Scan(&pid)
		return pid, err == nil
	})
	t.Logf("the job's drop, pid %d, waits on the virtualxid of the holder, pid %d, holding ib_things", drop, holder)
	requireBuiltByTheJob(t, rig.database, drop)
	givesBack()
	if holders := migrateRead[[]int32](t, rig.database, `select coalesce(array_agg(distinct pid order by pid), '{}') from pg_locks
		where locktype = 'relation' and granted and relation = 'public.ib_things'::regclass`); len(holders) != 1 || holders[0] != drop {
		t.Fatalf("once the holder gave its lock back, the sessions %v hold a lock on ib_things; want the job's drop, pid %d, alone", holders, drop)
	}
	code, output, took := rig.migrate(t, rig.env(indexBuildMigrations(t, thingsTable, thingsKind, "alter table ib_things add column note2 text;"), 1))
	requireMigrateRan(t, code, output, took, 0, pgmigrate.LockTimeoutRetryBudget)
	requireVersionsRecorded(t, rig.database, indexBuildVersion(3))
	if state := migrateRead[string](t, rig.database, `select coalesce((select state from pg_stat_activity where pid = $1), '')`, holder); state != "idle in transaction" {
		t.Errorf("once migrate has exited the holder is %q; want its transaction still open, idle in transaction", state)
	}
	release()
	if oid := awaitValidIndex(t, rig.database, "ib_things_kind"); oid == leftover {
		t.Errorf("ib_things_kind turned valid under the leftover's oid %d; want the leftover dropped and the index built again", leftover)
	}
	process.awaitLog(t, `msg="dispatch: dropped the INVALID index of an owed build"`, " index=public.ib_things_kind ")
}

// c-index-declarations parts (1) to (3), at bound 1 with the overdue bound and the read interval at
// a second. (1) While H holds an older snapshot, migrate of a later build, whose last extra
// migration is the marked build of ib_decl_k on ib_decl_t, a table of rows, records it owed and
// declares it. E, a job process of an earlier build, whose extra migrations lack that build,
// writes the overdue line of ib_decl_k exactly once at each of two successive reads and starts no
// build of it, its job building its own set alone. Once H ends, a job process of the later build
// builds the index; E's next read writes no line of it, the declaration stays, and the test stops
// that process, so no job of the later build builds the index again. (2) The test drops the index:
// E's next read writes the overdue line again. (3) The test builds the index again with the marked
// migration's own statement; a process of a still later build, which lists the index as no longer
// owed and runs no job, serves and its read deletes the declaration; the test drops the index, and
// E writes no line of it over its next two reads. The read marker (declareReadMarker) tells E's
// reads apart.
func TestIndexBuildAnEarlierBuildReportsAnIndexOnlyALaterBuildDeclared(t *testing.T) {
	// Not parallel: bounded by wall time, the overdue check's reads a second apart, over which the
	// test reads that no line names ib_decl_k.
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
	e := startDispatchProcessWith(t, rig.url, jobProcessEnv(earlier))
	e.waitHealthy(t)

	for _, line := range requireOverdueAtEachRead(t, overdueReads(t, e, 2), "ib_decl_k", " table=public.ib_decl_t ") {
		t.Log(line)
	}
	if lines := e.logLines(`msg="`+owedIndexBuildingLine+`"`, " index=public.ib_decl_k "); len(lines) != 0 {
		t.Errorf("the earlier build's process logged %q; want no build of ib_decl_k, which its set lacks", lines)
	}
	release()
	l := startDispatchProcessWith(t, rig.url, jobProcessEnv(later))
	l.waitHealthy(t)
	awaitValidIndex(t, rig.database, "ib_decl_k")
	l.awaitLog(t, `msg="`+owedIndexBuildingLine+`"`, " index=public.ib_decl_k ")
	requireNoOverdue(t, overdueReads(t, e, 1), "ib_decl_k", "once the later build's process built the index")
	if !declared() {
		t.Error("the declaration of ib_decl_k is gone once its index is valid; want it kept")
	}
	l.Terminate(t)
	l.WaitExit(t, "SIGTERM")

	migrateSQL(t, rig.database, `drop index ib_decl_k`)
	requireOverdueAtEachRead(t, overdueReads(t, e, 1), "ib_decl_k", " table=public.ib_decl_t ")

	migrateSQL(t, rig.database, `create index concurrently if not exists ib_decl_k on ib_decl_t (k)`)
	if _, valid, _ := indexState(t, rig.database, "ib_decl_k"); !valid {
		t.Fatal("ib_decl_k built by hand is not valid")
	}
	still := maps.Clone(later)
	still["DISPATCH_TEST_NO_LONGER_OWED_INDEXES"] = "public.ib_decl_k"
	s := startDispatchProcessWith(t, rig.url, noJobProcessEnv(still))
	s.waitHealthy(t)
	overdueReads(t, s, 1)
	if declared() {
		t.Error("index_build_declarations still holds ib_decl_k after a read of the still later build's process, which lists it as no longer owed; want the row deleted")
	}
	migrateSQL(t, rig.database, `drop index ib_decl_k`)
	requireNoOverdue(t, overdueReads(t, e, 2), "ib_decl_k", "once the still later build's process deleted its declaration")
}
