package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// withoutSearchIndexesForBoot is a store at the head whose search indexes are dropped, as a
// database that ran every migration and that no boot's build holds them in, which the clones of
// storetest's template, built with them, are not.
func withoutSearchIndexesForBoot(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, index := range store.SearchIndexes() {
		if _, err := database.Pool.Exec(ctx, "drop index "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
	}
	requireBootSearchIndexesReady(t, database, false, "with every search index dropped")
	return database
}

// requireBootSearchIndexesReady holds store.SearchIndexesReady to want.
func requireBootSearchIndexesReady(t *testing.T, database *store.Store, want bool, when string) {
	t.Helper()
	ready, err := database.SearchIndexesReady(context.Background())
	if err != nil || ready != want {
		t.Fatalf("%s: SearchIndexesReady answered %t, %v; want %t", when, ready, err, want)
	}
}

// A boot on a search_items as small as every test's builds the search indexes before it serves
// (buildSearchIndexesAtBoot): the process logs the build ahead of its listening line, starts no
// background build, and once it is healthy every index is built. A boot that left them to the
// background, as one does on a large table, would serve before the build and log the background
// line instead.
func TestABootOnASmallSearchTableBuildsTheSearchIndexesBeforeItServes(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	process.waitHealthy(t)
	output := process.Output.String()
	built := strings.Index(output, `msg="`+searchIndexesBeforeServingLine+`"`)
	listening := strings.Index(output, process.listeningLine())
	if built < 0 || listening < 0 || built > listening {
		t.Fatalf("the boot's line %q is at %d of its output and its listening line at %d; want the build logged before the process listens:\n%s",
			searchIndexesBeforeServingLine, built, listening, output)
	}
	if lines := process.logLines(searchIndexesBackgroundLine); len(lines) != 0 {
		t.Fatalf("a boot on a small table logged %q: %q; want the build before serving alone", searchIndexesBackgroundLine, lines)
	}
	t.Log(process.logLines(searchIndexesBeforeServingLine)[0])
	requireBootSearchIndexesReady(t, database, true, "once the process is healthy")
}

// A boot whose search_items reads as larger than searchIndexSyncLimit (the test hook
// DISPATCH_TEST_SEARCH_INDEX_BACKGROUND, since no test can afford such a table) leaves the search
// indexes to a background task and serves at once. The test holds the build's key on a session of
// its own, as the backend of a process killed in mid-build holds it, so the task finds it held:
// the process serves, logs that another session holds the key, and answers a search of the present
// 200 from the indexes that are built, none, marked degraded indexes_building. Once the test lets
// the key go, the task's next try, DISPATCH_TEST_SEARCH_INDEX_RETRY later, builds every index, and
// the same search answers 200 unmarked.
func TestABootOnALargeSearchTableBuildsTheSearchIndexesWhileItServes(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.SearchIndexLockKey); err != nil {
		t.Fatalf("hold the search index build's key: %v", err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND": "1",
		"DISPATCH_TEST_SEARCH_INDEX_RETRY":      (200 * time.Millisecond).String(),
	}})
	process.waitHealthy(t)
	if lines := process.logLines(searchIndexesBackgroundLine); len(lines) != 1 {
		t.Fatalf("the boot logged %q %d times: %q; want once", searchIndexesBackgroundLine, len(lines), lines)
	}
	process.waitForLog(t, 30*time.Second, `msg="dispatch: another session holds the search index build's advisory lock`)
	const search = "/api/v1/search?q=orrery&keywords_only=true"
	answer := process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin))
	var degraded struct{ Degraded string }
	_ = json.Unmarshal(answer.body, &degraded)
	if answer.status != http.StatusOK || degraded.Degraded != contracts.SearchDegradedIndexesBuilding {
		t.Fatalf("GET %s while the key holds the build off answered %d %s; want 200 marked degraded %s", search, answer.status, answer.body, contracts.SearchDegradedIndexesBuilding)
	}
	requireBootSearchIndexesReady(t, database, false, "while the key holds the build off")
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.SearchIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	process.waitForLog(t, 60*time.Second, `msg="dispatch: built the search indexes in the background`)
	requireBootSearchIndexesReady(t, database, true, "once the background build logged its end")
	answer = process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin))
	degraded.Degraded = ""
	_ = json.Unmarshal(answer.body, &degraded)
	if answer.status != http.StatusOK || degraded.Degraded != "" {
		t.Fatalf("GET %s after the background build answered %d %s; want 200 unmarked", search, answer.status, answer.body)
	}
}

// TestABootServesWhileGraphsBuild: on a search_items as small as every test's, while a session of
// the test's own holds store.MeaningGraphBuildsKey, as running meaning graph builds hold it, the
// boot's build of the search indexes stops (store.ErrMeaningGraphBuildsRunning): the boot logs so
// at INFO and no build failure at ERROR, leaves the indexes to the background task and serves at
// once, its search of the present answering 200 marked degraded indexes_building. The task logs
// that it waits for the graph builds, and once the test lets the key go, its next try,
// DISPATCH_TEST_SEARCH_INDEX_RETRY later, builds every index.
func TestABootServesWhileGraphsBuild(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock_shared($1)", store.MeaningGraphBuildsKey); err != nil {
		t.Fatalf("hold the meaning graph builds' key: %v", err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_SEARCH_INDEX_RETRY": (200 * time.Millisecond).String(),
	}})
	process.waitHealthy(t)
	stopped := process.logLines(`msg="` + searchIndexesGraphsRunningLine + `"`)
	if len(stopped) != 1 || !strings.Contains(stopped[0], "level=INFO") {
		t.Fatalf("the boot logged %q as %q; want it once, at INFO", searchIndexesGraphsRunningLine, stopped)
	}
	if failed := process.logLines(`msg="` + searchIndexesBuildFailedLine + `"`); len(failed) != 0 {
		t.Fatalf("the boot logged %q: %q; want no failure while graph builds run", searchIndexesBuildFailedLine, failed)
	}
	answer := process.send(t, http.MethodGet, presentSearch, "", asUser(dispatchTestLogin))
	var degraded struct{ Degraded string }
	_ = json.Unmarshal(answer.body, &degraded)
	if answer.status != http.StatusOK || degraded.Degraded != contracts.SearchDegradedIndexesBuilding {
		t.Fatalf("GET %s while graph builds run answered %d %s; want 200 marked degraded %s", presentSearch, answer.status, answer.body, contracts.SearchDegradedIndexesBuilding)
	}
	process.waitForLog(t, 30*time.Second, `msg="dispatch: meaning graph builds are running; the search index build waits for them"`)
	requireBootSearchIndexesReady(t, database, false, "while graph builds run")
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock_shared($1)", store.MeaningGraphBuildsKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	process.waitForLog(t, 60*time.Second, `msg="dispatch: built the search indexes in the background`)
	requireBootSearchIndexesReady(t, database, true, "once the background build logged its end")
}

// presentSearch is a search of the present, which reads the valid search indexes and answers
// 200 marked degraded indexes_building while any are not built (api's searchIndexesMissing).
const presentSearch = "/api/v1/search?q=orrery&keywords_only=true"

// requireNoSearchIndexBuildLogged fails the test where process logged any of messages, each a
// line of a build of the search indexes it must not have made; when says at which moment the test
// reads its output.
func requireNoSearchIndexBuildLogged(t *testing.T, process *dispatchProcess, when string, messages ...string) {
	t.Helper()
	for _, message := range messages {
		if lines := process.logLines(`msg="` + message + `"`); len(lines) != 0 {
			t.Fatalf("%s, the step-on process logged %q: %q; want no build of its own", when, message, lines)
		}
	}
}

// envoy-dispatch migrate on a search_items as small as every test's builds the search indexes
// after its release passes (migrateRelease), so they are all built once it exits. The step-on
// process it releases builds none before it is ready, finds them built once it is, logs no build
// of its own, neither the boot's lines nor store's line for each index it builds, and answers a
// search of the present 200 as soon as /readyz answers 200. A migrate that left them to the
// serving process would exit with every index still missing.
func TestMigrateOnASmallSearchTableBuildsTheSearchIndexesForAStepOnProcess(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	env := stepEnvironment(t, database)
	output := releaseResult(t, env, 0, "", "migrate")
	requireBootSearchIndexesReady(t, database, true, "once migrate exited")
	if !strings.Contains(output, `msg="`+searchIndexesMigrateBuiltLine+`"`) {
		t.Fatalf("migrate built the search indexes without its line %q:\n%s", searchIndexesMigrateBuiltLine, output)
	}
	process := stepProcess(t, database, env)
	waitReadyz(t, process)
	if answer := process.send(t, http.MethodGet, presentSearch, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("GET %s once /readyz answered 200 answered %d %s; want 200", presentSearch, answer.status, answer.body)
	}
	requireNoSearchIndexBuildLogged(t, process, "once it was ready",
		searchIndexesBeforeServingLine, searchIndexesBackgroundLine, "dispatch: building a search index", searchIndexesOnceReadyLine)
}

// envoy-dispatch migrate on a search_items that reads as larger than searchIndexSyncLimit (the
// test hook DISPATCH_TEST_SEARCH_INDEX_BACKGROUND, which migrate honours as the boot does) builds
// no search index and says the serving processes build them. The step-on process builds none
// before it is ready either, though the same hook would have the boot's build log its background
// line: /readyz answers 200 while a search of the present answers 200 marked degraded
// indexes_building. Once ready, the process finds them missing and starts the background task
// (startSearchIndexBuildOnceReady), which the test's hold of the build's key keeps waiting, as in
// TestABootOnALargeSearchTableBuildsTheSearchIndexesWhileItServes; once the test lets the key go,
// the task's next try builds every index and the same search answers 200 unmarked.
func TestAStepOnProcessBuildsTheSearchIndexesInTheBackgroundOnceReady(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.SearchIndexLockKey); err != nil {
		t.Fatalf("hold the search index build's key: %v", err)
	}
	env := stepEnvironment(t, database)
	env["DISPATCH_TEST_HOOKS"], env["DISPATCH_TEST_SEARCH_INDEX_BACKGROUND"] = "1", "1"
	env["DISPATCH_TEST_SEARCH_INDEX_RETRY"] = (200 * time.Millisecond).String()
	output := releaseResult(t, env, 0, `msg="`+searchIndexesMigrateBackgroundLine+`"`, "migrate")
	if strings.Contains(output, searchIndexesMigrateBuiltLine) {
		t.Fatalf("migrate with the table read as past the limit logged %q; want no build:\n%s", searchIndexesMigrateBuiltLine, output)
	}
	requireBootSearchIndexesReady(t, database, false, "once migrate exited")
	process := stepProcess(t, database, env)
	waitReadyz(t, process)
	answer := process.send(t, http.MethodGet, presentSearch, "", asUser(dispatchTestLogin))
	var degraded struct{ Degraded string }
	_ = json.Unmarshal(answer.body, &degraded)
	if answer.status != http.StatusOK || degraded.Degraded != contracts.SearchDegradedIndexesBuilding {
		t.Fatalf("GET %s while the key holds the build off answered %d %s; want 200 marked degraded %s", presentSearch, answer.status, answer.body, contracts.SearchDegradedIndexesBuilding)
	}
	requireNoSearchIndexBuildLogged(t, process, "once it was ready", searchIndexesBeforeServingLine, searchIndexesBackgroundLine)
	process.waitForLog(t, 30*time.Second, `msg="`+searchIndexesOnceReadyLine+`"`)
	process.waitForLog(t, 30*time.Second, `msg="dispatch: another session holds the search index build's advisory lock`)
	requireBootSearchIndexesReady(t, database, false, "while the key holds the build off")
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.SearchIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	process.waitForLog(t, 60*time.Second, `msg="dispatch: built the search indexes in the background`)
	requireBootSearchIndexesReady(t, database, true, "once the background build logged its end")
	answer = process.send(t, http.MethodGet, presentSearch, "", asUser(dispatchTestLogin))
	var unmarked struct{ Degraded string }
	if err := json.Unmarshal(answer.body, &unmarked); err != nil {
		t.Fatalf("decode GET %s after the background build: %v; body %s", presentSearch, err, answer.body)
	}
	if answer.status != http.StatusOK || unmarked.Degraded != "" {
		t.Fatalf("GET %s after the background build answered %d %s; want 200 unmarked", presentSearch, answer.status, answer.body)
	}
}
