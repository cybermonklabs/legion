package main

import (
	"context"
	"encoding/json"
	"net/http"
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
	built := process.logIndex(logLine(searchIndexesBeforeServingLine))
	listening := process.logIndex(process.listeningLine())
	if built < 0 || listening < 0 || built > listening {
		t.Fatalf("the boot's line %q is line %d of its log and its listening line is line %d; want the build logged before the process listens:\n%s",
			searchIndexesBeforeServingLine, built, listening, process.Output.String())
	}
	if lines := process.logLines(logLine(searchIndexesBackgroundLine)); len(lines) != 0 {
		t.Fatalf("a boot on a small table logged %q:\n%s\nwant the build before serving alone", searchIndexesBackgroundLine, rawLines(lines))
	}
	t.Log(process.logLines(logLine(searchIndexesBeforeServingLine))[0].Raw)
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
	if lines := process.logLines(logLine(searchIndexesBackgroundLine)); len(lines) != 1 {
		t.Fatalf("the boot logged %q %d times:\n%s\nwant once", searchIndexesBackgroundLine, len(lines), rawLines(lines))
	}
	process.waitForLog(t, 30*time.Second, logLineStarting("dispatch: another session holds the search index build's advisory lock"))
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
	process.waitForLog(t, 60*time.Second, logLineStarting("dispatch: built the search indexes in the background"))
	requireBootSearchIndexesReady(t, database, true, "once the background build logged its end")
	answer = process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin))
	degraded.Degraded = ""
	_ = json.Unmarshal(answer.body, &degraded)
	if answer.status != http.StatusOK || degraded.Degraded != "" {
		t.Fatalf("GET %s after the background build answered %d %s; want 200 unmarked", search, answer.status, answer.body)
	}
}
