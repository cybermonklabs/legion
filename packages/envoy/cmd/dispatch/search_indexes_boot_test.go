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

// A process whose roles do not run the background build (jobSearchIndexBuild is worker's) leaves
// the search indexes of a table it reads as large to a worker process: its boot logs that a worker
// process builds them, never that it builds them itself, and it serves.
func TestABootWhoseRolesLackWorkerLeavesTheSearchIndexesToAWorkerProcess(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_ROLES":                        "api,rooms",
		"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND": "1",
	}})
	process.waitHealthy(t)
	if lines := process.logLines(searchIndexesWorkerBuildsLine); len(lines) != 1 {
		t.Fatalf("the boot logged %q %d times: %q; want once", searchIndexesWorkerBuildsLine, len(lines), lines)
	}
	if lines := process.logLines(searchIndexesBackgroundLine); len(lines) != 0 {
		t.Fatalf("a process of roles api,rooms logged %q: %q; want a worker process named as the builder", searchIndexesBackgroundLine, lines)
	}
	if jobs := process.logLines(`msg="dispatch: jobs"`); len(jobs) != 1 || strings.Contains(jobs[0], "search index build") {
		t.Fatalf("a process of roles api,rooms logged its jobs as %q; want one line without the search index build", jobs)
	}
}
