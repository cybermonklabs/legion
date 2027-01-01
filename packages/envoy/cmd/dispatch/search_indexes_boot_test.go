package main

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func requireBootSearchIndexesReady(t *testing.T, database *store.Store, want bool, when string) {
	t.Helper()
	ready, err := database.SearchIndexesReady(context.Background())
	if err != nil || ready != want {
		t.Fatalf("%s: SearchIndexesReady answered %t, %v; want %t", when, ready, err, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestABootOnASmallSearchTableBuildsTheSearchIndexesBeforeItServes(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	process.waitHealthy(t)
	built := process.logIndex(logLine(searchIndexesBeforeServingLine))
	listening := process.logIndex(process.listeningWant())
	if built < 0 || listening < 0 || built > listening {
		t.Fatalf("the boot's line %q is line %d of its log and its listening line is line %d; want the build logged before the process listens:\n%s",
			searchIndexesBeforeServingLine, built, listening, process.Output.String())
	}
	process.awaitLinesQueuedSoFar(t)
	if lines := process.linesMatching(logLine(searchIndexesBackgroundLine)); len(lines) != 0 {
		t.Fatalf("a boot on a small table logged %q:\n%s\nwant the build before serving alone", searchIndexesBackgroundLine, rawLines(lines))
	}
	t.Log(process.linesMatching(logLine(searchIndexesBeforeServingLine))[0].Raw)
	requireBootSearchIndexesReady(t, database, true, "once the process is healthy")
}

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
	process.awaitLinesQueuedSoFar(t)
	if lines := process.linesMatching(logLine(searchIndexesBackgroundLine)); len(lines) != 1 {
		t.Fatalf("the boot logged %q %d times:\n%s\nwant once", searchIndexesBackgroundLine, len(lines), rawLines(lines))
	}
	process.waitForLoggedLine(t, 30*time.Second, logLineStarting("dispatch: another session holds the search index build's advisory lock"))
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
	process.waitForLoggedLine(t, 60*time.Second, logLineStarting("dispatch: built the search indexes in the background"))
	requireBootSearchIndexesReady(t, database, true, "once the background build logged its end")
	answer = process.send(t, http.MethodGet, search, "", asUser(dispatchTestLogin))
	degraded.Degraded = ""
	_ = json.Unmarshal(answer.body, &degraded)
	if answer.status != http.StatusOK || degraded.Degraded != "" {
		t.Fatalf("GET %s after the background build answered %d %s; want 200 unmarked", search, answer.status, answer.body)
	}
}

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
	answer := process.send(t, http.MethodGet, presentSearch, "", asUser(dispatchTestLogin))
	var degraded struct{ Degraded string }
	_ = json.Unmarshal(answer.body, &degraded)
	if answer.status != http.StatusOK || degraded.Degraded != contracts.SearchDegradedIndexesBuilding {
		t.Fatalf("GET %s while graph builds run answered %d %s; want 200 marked degraded %s", presentSearch, answer.status, answer.body, contracts.SearchDegradedIndexesBuilding)
	}
	requireBootSearchIndexesReady(t, database, false, "while graph builds run")
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock_shared($1)", store.MeaningGraphBuildsKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	testwait.Until(t, "the search indexes to be ready after graph builds end", func() (withOutput[bool], bool) {
		ready, err := database.SearchIndexesReady(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return readWith(ready, process.Output), ready
	})
}

func TestABootWhoseRolesLackWorkerLeavesTheSearchIndexesToAWorkerProcess(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_ROLES":                        "api,rooms",
		"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND": "1",
	}})
	process.waitHealthy(t)
	process.awaitLinesQueuedSoFar(t)
	if lines := process.linesMatching(logLine(searchIndexesWorkerBuildsLine)); len(lines) != 1 {
		t.Fatalf("the boot logged %q %d times: %q; want once", searchIndexesWorkerBuildsLine, len(lines), rawLines(lines))
	}
	if lines := process.linesMatching(logLine(searchIndexesBackgroundLine)); len(lines) != 0 {
		t.Fatalf("a process of roles api,rooms logged %q: %q; want a worker process named as the builder", searchIndexesBackgroundLine, rawLines(lines))
	}
	if jobs := process.linesMatching(logLine("dispatch: jobs")); len(jobs) != 1 || strings.Contains(jobs[0].Raw, "search index build") {
		t.Fatalf("a process of roles api,rooms logged its jobs as %q; want one line without the search index build", rawLines(jobs))
	}
}

const presentSearch = "/api/v1/search?q=orrery&keywords_only=true"

func requireNoSearchIndexBuildLogged(t *testing.T, process *dispatchProcess, when string, messages ...string) {
	t.Helper()
	process.awaitLinesQueuedSoFar(t)
	for _, message := range messages {
		if lines := process.linesMatching(logLine(message)); len(lines) != 0 {
			t.Fatalf("%s, the step-on process logged %q: %q; want no build of its own", when, message, rawLines(lines))
		}
	}
}

func TestMigrateOnASmallSearchTableBuildsTheSearchIndexesForAStepOnProcess(t *testing.T) {
	t.Parallel()
	database := withoutSearchIndexesForBoot(t)
	env := stepEnvironment(t, database)
	output := releaseResult(t, env, 0, "", "migrate")
	requireBootSearchIndexesReady(t, database, true, "once migrate exited")
	if !logLine(searchIndexesMigrateBuiltLine).in(output) {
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
	env["DISPATCH_TEST_SEARCH_INDEX_BACKGROUND"] = "1"
	env["DISPATCH_TEST_SEARCH_INDEX_RETRY"] = (200 * time.Millisecond).String()
	output := releaseResult(t, env, 0, "", "migrate")
	if !logLine(searchIndexesMigrateBackgroundLine).in(output) {
		t.Fatalf("migrate with the table read as past the limit logged no line %q:\n%s", searchIndexesMigrateBackgroundLine, output)
	}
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
	process.waitForLoggedLine(t, 30*time.Second, logLine(searchIndexesOnceReadyLine))
	process.waitForLoggedLine(t, 30*time.Second, logLineStarting("dispatch: another session holds the search index build's advisory lock"))
	requireBootSearchIndexesReady(t, database, false, "while the key holds the build off")
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.SearchIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	process.waitForLoggedLine(t, 60*time.Second, logLineStarting("dispatch: built the search indexes in the background"))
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

// envoy-dispatch migrate on a small search_items whose search indexes are missing leaves them to
// the worker processes, rather than wait, while another session holds the search index build's
// key: with H holding store.SearchIndexLockKey through the whole run, migrate exits 0 within 2
// minutes of its start, having logged at INFO that the builds would wait, with why naming the key,
// and having built no search index. The control is a migrate that polls the key until it is free,
// which has not exited 2 minutes after its start.
func TestMigrateLeavesTheSearchIndexesToTheWorkersWhileAnotherSessionHoldsTheirKey(t *testing.T) {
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
	process := startReleaseCommand(t, stepEnvironment(t, database), "migrate")
	const bound = 2 * time.Minute
	due, cancel := context.WithTimeout(testwait.Context(t), bound)
	defer cancel()
	select {
	case <-process.Exited:
	case <-due.Done():
		t.Fatalf("migrate had not exited within %s of its start, or by the test binary's deadline, while H held the search index build's key; want it to leave the indexes to the workers and exit 0:\n%s", bound, process.Output.String())
	}
	releaseProcessExit(t, process, 0)
	output := process.Output.String()
	deferred := logLine(searchIndexesMigrateDeferredLine).at("INFO").holding("why", "store.SearchIndexLockKey")
	if !deferred.in(output) {
		t.Fatalf("migrate beside H logged no line of %s:\n%s", deferred, output)
	}
	if strings.Contains(output, "dispatch: building a search index") {
		t.Fatalf("migrate beside H started a search index build:\n%s", output)
	}
	requireBootSearchIndexesReady(t, database, false, "once migrate exited beside H")
}

// TestTheFileSearchSettingDecidesWhetherASearchFindsAnUploadedFile: a process without the setting
// stores the text of an upload, and its search finds a comment by a word that the file holds too,
// and not the file. A process with the value all then finds the file with nothing written in
// between, and one with a value that the setting does not have does not start.
func TestTheFileSearchSettingDecidesWhetherASearchFindsAnUploadedFile(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	databaseURL := databaseURLOf(t, database)
	start := func(env map[string]string) *dispatchProcess {
		t.Helper()
		return startDispatchProcessWith(t, databaseURL, dispatchOptions{Env: env})
	}
	awaitFound := func(process *dispatchProcess, ids ...string) []string {
		t.Helper()
		return testwait.Until(t, "a search for quokkaline to find what holds it", func() ([]string, bool) {
			var answer struct{ Results []struct{ ID string } }
			if err := json.Unmarshal(process.call(t, http.MethodGet, "/api/v1/search?q=quokkaline&keywords_only=true", "", http.StatusOK), &answer); err != nil {
				t.Fatal(err)
			}
			var found []string
			for _, hit := range answer.Results {
				found = append(found, hit.ID)
			}
			return found, !slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(found, id) })
		})
	}

	unset := start(nil)
	unset.waitHealthy(t)
	if _, err := database.Pool.Exec(testwait.Context(t), `insert into projects (key, name, default_assignee) values ('LEDGER', 'Ledgers', $1)`, dispatchTestLogin); err != nil {
		t.Fatal(err)
	}
	var issue struct{ Key string }
	if err := json.Unmarshal(unset.call(t, http.MethodPost, "/api/v1/issues", `{"project":"LEDGER","title":"Ledgers","spec":"A spec.","force":true}`, http.StatusCreated), &issue); err != nil {
		t.Fatal(err)
	}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("file", "audit.log")
	if err == nil {
		_, err = part.Write([]byte("the quokkaline ledger balances\n"))
	}
	if err == nil {
		err = writer.WriteField("name", "audit.log")
	}
	if err == nil {
		err = writer.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	header := asUser(dispatchTestLogin)
	header.Set("Content-Type", writer.FormDataContentType())
	answer := unset.send(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", form.String(), header)
	var uploaded struct {
		Artifact struct{ ID, Kind string } `json:"artifact"`
	}
	if err := json.Unmarshal(answer.body, &uploaded); err != nil || answer.status != http.StatusCreated || uploaded.Artifact.Kind != "file" {
		t.Fatalf("upload the file: %s (%v), want 201 and a file", answer, err)
	}
	file := uploaded.Artifact.ID
	var comment struct{ ID string }
	if err := json.Unmarshal(unset.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", `{"body":"About the quokkaline."}`, http.StatusCreated), &comment); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the worker to empty the search items queue", func() (int, bool) {
		var queued int
		if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from search_items_queue`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued, queued == 0
	})
	if found := awaitFound(unset, comment.ID); slices.Contains(found, file) {
		t.Fatalf("without the setting a search found %v, want the comment %s and not the file %s", found, comment.ID, file)
	}
	var state string
	if err := database.Pool.QueryRow(testwait.Context(t), `select state from file_text where artifact_id = $1`, file).Scan(&state); err != nil || state != "text" {
		t.Fatalf("without the setting the file's text is in state %q (%v), want text", state, err)
	}
	unset.Terminate(t)
	unset.WaitExit(t, "SIGTERM")

	all := start(map[string]string{"DISPATCH_FILE_SEARCH": "all"})
	all.waitHealthy(t)
	awaitFound(all, comment.ID, file)
	all.Terminate(t)
	all.WaitExit(t, "SIGTERM")

	refused := start(map[string]string{"DISPATCH_FILE_SEARCH": "on"})
	refused.WaitExit(t, "its refused boot")
	const refusal = `DISPATCH_FILE_SEARCH=\"on\" (expected off, uploads or all)`
	if code := refused.Cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(refused.Output.String(), refusal) {
		t.Errorf("the boot with an unknown value exited %d, want 1 with the text %q:\n%s", code, refusal, refused.Output)
	}
}
