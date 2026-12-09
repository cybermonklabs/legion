package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// withoutSearchIndexesForBoot is a store at the head whose search indexes are dropped, as a
// database that ran every migration and that no boot's build holds them in, which the clones of
// storetest's template, built with them, are not.
func withoutSearchIndexesForBoot(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	dropBootIndexes(t, database, store.SearchIndexes(), database.SearchIndexesReady, "the search indexes")
	return database
}

// dropBootIndexes drops each of indexes from database and holds ready, the store's read of
// whether they are built, to false; what names them.
func dropBootIndexes(t *testing.T, database *store.Store, indexes []store.SearchIndex, ready func(context.Context) (bool, error), what string) {
	t.Helper()
	for _, index := range indexes {
		if _, err := database.Pool.Exec(context.Background(), "drop index "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
	}
	requireBootIndexesReady(t, ready, what, false, "with every one of "+what+" dropped")
}

// requireBootIndexesReady holds ready, the store's read of whether every index of one group is
// built (store.SearchIndexesReady, store.MeaningIndexesReady), to want; what names the indexes.
func requireBootIndexesReady(t *testing.T, ready func(context.Context) (bool, error), what string, want bool, when string) {
	t.Helper()
	built, err := ready(context.Background())
	if err != nil || built != want {
		t.Fatalf("%s: the read of whether %s are built answered %t, %v; want %t", when, what, built, err, want)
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
	requireBootIndexesReady(t, database.SearchIndexesReady, "the search indexes", true, "once the process is healthy")
}

// A boot whose search_items reads as larger than searchIndexSyncLimit (the test hook
// DISPATCH_TEST_SEARCH_INDEX_BACKGROUND, since no test can afford such a table) leaves the search
// indexes to a background task and serves at once. The test holds the build's key on a session of
// its own, as the backend of a process killed in mid-build holds it, so the task finds it held:
// the process serves, logs that another session holds the key, and answers a search of the present
// 503 SEARCH_ITEMS_NOT_FILLED, saying the indexes are still being built. Once the test lets the key
// go, the task's next try, DISPATCH_TEST_SEARCH_INDEX_RETRY later, builds every index, and the same
// search answers 200.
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
	if lines := process.logLines(searchIndexesBackgroundLine); len(lines) != 1 || !strings.Contains(lines[0], "table=search_items") {
		t.Fatalf("the boot logged %q %d times: %q; want once, for search_items", searchIndexesBackgroundLine, len(lines), lines)
	}
	process.waitForLog(t, 30*time.Second, `msg="dispatch: another session holds the search index build's advisory lock`)
	const search = "/api/v1/search?q=orrery&keywords_only=true"
	answer := process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin))
	var refusal struct{ Code, Error string }
	_ = json.Unmarshal(answer.body, &refusal)
	if answer.status != http.StatusServiceUnavailable || refusal.Code != "SEARCH_ITEMS_NOT_FILLED" || !strings.Contains(refusal.Error, "the search indexes are still being built") {
		t.Fatalf("GET %s while the key holds the build off answered %d %s; want 503 SEARCH_ITEMS_NOT_FILLED saying the indexes are still being built", search, answer.status, answer.body)
	}
	requireBootIndexesReady(t, database.SearchIndexesReady, "the search indexes", false, "while the key holds the build off")
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.SearchIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	process.waitForLog(t, 60*time.Second, `msg="dispatch: built the search indexes in the background`)
	requireBootIndexesReady(t, database.SearchIndexesReady, "the search indexes", true, "once the background build logged its end")
	if answer := process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("GET %s after the background build answered %d %s; want 200", search, answer.status, answer.body)
	}
}

// A boot decides for each table on its own size whether it builds its indexes before it serves
// (planSearchIndexesAtBoot). On a database whose search indexes and binary graphs are both to
// build, with embeddings read as larger than searchIndexSyncLimit (the test hook
// DISPATCH_TEST_MEANING_GRAPH_BACKGROUND), the boot builds the search indexes of the small
// search_items before it listens, logs the background line for embeddings alone, and answers a
// search of the present 200 as soon as it is healthy; the background task then builds both graphs.
// A boot that let embeddings' size send search_items' indexes to the background too would log the
// background line for search_items and answer that search 503 SEARCH_ITEMS_NOT_FILLED.
func TestABootOnASmallSearchTableBuildsItsIndexesBeforeItServesWhateverEmbeddingsHolds(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	dropBootIndexes(t, database, store.MeaningIndexes(), database.MeaningIndexesReady, "the binary graphs")
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_MEANING_GRAPH_BACKGROUND": "1",
		"DISPATCH_TEST_SEARCH_INDEX_RETRY":       (200 * time.Millisecond).String(),
	}})
	process.waitHealthy(t)
	const search = "/api/v1/search?q=orrery&keywords_only=true"
	if answer := process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("GET %s once the process is healthy answered %d %s; want 200, the search indexes built before serving", search, answer.status, answer.body)
	}
	output := process.Output.String()
	built := strings.Index(output, `msg="`+searchIndexesBeforeServingLine+`"`)
	listening := strings.Index(output, process.listeningLine())
	if built < 0 || listening < 0 || built > listening {
		t.Fatalf("the boot's line %q is at %d of its output and its listening line at %d; want the build logged before the process listens:\n%s",
			searchIndexesBeforeServingLine, built, listening, output)
	}
	if lines := process.logLines(searchIndexesBackgroundLine); len(lines) != 1 || !strings.Contains(lines[0], "table=embeddings") {
		t.Fatalf("the boot logged %q %d times: %q; want once, for embeddings alone", searchIndexesBackgroundLine, len(lines), lines)
	}
	process.waitForLog(t, 60*time.Second, `msg="dispatch: built the search indexes in the background`)
	requireBootIndexesReady(t, database.MeaningIndexesReady, "the binary graphs", true, "once the background build logged its end")
}

// A boot that would build a small table's indexes before it serves waits for another session's
// key at most one of the background task's intervals between tries (DISPATCH_TEST_SEARCH_INDEX_RETRY
// here), and then leaves the build to that task and serves (buildSearchIndexesBeforeServing): the
// holder can be a process building the binary graphs of a large embeddings, which holds the key for
// tens of minutes. The test holds the key on a session of its own while the boot starts: the
// process logs that it waited past its wait and serves, answering a search of the present 503
// SEARCH_ITEMS_NOT_FILLED; once the test lets the key go, the task builds the search indexes and the
// same search answers 200. A boot that waited for the key would not serve until the key was free.
func TestABootThatFindsTheKeyHeldPastItsWaitBuildsTheSearchIndexesWhileItServes(t *testing.T) {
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
		"DISPATCH_TEST_SEARCH_INDEX_RETRY": (200 * time.Millisecond).String(),
	}})
	process.waitHealthy(t)
	if lines := process.logLines(searchIndexBootWaitLine); len(lines) != 1 {
		t.Fatalf("the boot logged %q %d times: %q; want once", searchIndexBootWaitLine, len(lines), lines)
	}
	if lines := process.logLines(searchIndexesBeforeServingLine); len(lines) != 0 {
		t.Fatalf("the boot logged %q while the key was held: %q", searchIndexesBeforeServingLine, lines)
	}
	const search = "/api/v1/search?q=orrery&keywords_only=true"
	answer := process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin))
	var refusal struct{ Code, Error string }
	_ = json.Unmarshal(answer.body, &refusal)
	if answer.status != http.StatusServiceUnavailable || refusal.Code != "SEARCH_ITEMS_NOT_FILLED" {
		t.Fatalf("GET %s while the key holds the build off answered %d %s; want 503 SEARCH_ITEMS_NOT_FILLED", search, answer.status, answer.body)
	}
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.SearchIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	process.waitForLog(t, 60*time.Second, `msg="dispatch: built the search indexes in the background`)
	requireBootIndexesReady(t, database.SearchIndexesReady, "the search indexes", true, "once the background build logged its end")
	if answer := process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("GET %s after the background build answered %d %s; want 200", search, answer.status, answer.body)
	}
}

// planSearchIndexesAtBoot decides for each table on its own readings: a small search_items whose
// search indexes are to build keeps them before serving whether embeddings is large or the read of
// whether its graphs are built fails, and the graphs go to the background on embeddings' own
// readings; the same holds the other way about. The reads are stand-ins, since no test database
// fails one read of the catalog and answers the next.
func TestTheBootDecidesForEachTableOnItsOwnReadings(t *testing.T) {
	t.Parallel()
	refused := errors.New("the stand-in's read failed")
	type reading struct {
		ready    bool
		readyErr error
		bytes    int64
		sizeErr  error
	}
	table := func(name string, builds store.SearchIndexTables, read reading) bootIndexTable {
		return bootIndexTable{table: name, what: "the indexes of " + name, builds: builds,
			ready: func(context.Context) (bool, error) { return read.ready, read.readyErr },
			size:  func(context.Context) (int64, error) { return read.bytes, read.sizeErr }}
	}
	small, large := reading{bytes: 16 << 10}, reading{bytes: searchIndexSyncLimit + 1}
	for _, row := range []struct {
		name                    string
		searchItems, embeddings reading
		before, background      store.SearchIndexTables
	}{
		{"both small", small, small, store.SearchItemsTable | store.EmbeddingsTable, 0},
		{"a large embeddings", small, large, store.SearchItemsTable, store.EmbeddingsTable},
		{"the read of the graphs fails", small, reading{readyErr: refused}, store.SearchItemsTable, store.EmbeddingsTable},
		{"the size of embeddings fails", small, reading{sizeErr: refused}, store.SearchItemsTable, store.EmbeddingsTable},
		{"the graphs built", small, reading{ready: true}, store.SearchItemsTable, 0},
		{"a large search_items", large, small, store.EmbeddingsTable, store.SearchItemsTable},
		{"the read of the search indexes fails", reading{readyErr: refused}, small, store.EmbeddingsTable, store.SearchItemsTable},
		{"every index built", reading{ready: true}, reading{ready: true}, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			before, background := planSearchIndexesAtBoot(context.Background(), []bootIndexTable{
				table("search_items", store.SearchItemsTable, row.searchItems),
				table("embeddings", store.EmbeddingsTable, row.embeddings),
			})
			if before != row.before || background != row.background {
				t.Errorf("the boot builds %b before serving and leaves %b to the background; want %b and %b", before, background, row.before, row.background)
			}
		})
	}
}
