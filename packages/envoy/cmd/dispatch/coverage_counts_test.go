package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	coverageFilledLine     = `msg="dispatch embedqueue: coverage counts filled"`
	coverageRecountedLine  = `msg="dispatch embedqueue: coverage counts recounted"`
	coverageFillFailedLine = `level=ERROR msg="dispatch embedqueue: coverage counts fill failed; it runs again later"`
)

const embedqueueTestdata = "../../internal/dispatch/embedqueue/testdata"

type coverageOracles struct {
	before, route, routeSettings string
}

func readCoverageOracle(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(embedqueueTestdata, name))
	if err != nil {
		t.Fatalf("read embedqueue's frozen coverage text: %v", err)
	}
	return string(text)
}

func readCoverageOracles(t *testing.T) coverageOracles {
	t.Helper()
	return coverageOracles{
		before:        readCoverageOracle(t, "main_coverage_query.sql"),
		route:         readCoverageOracle(t, "main_route_coverage_statement.sql"),
		routeSettings: readCoverageOracle(t, "main_route_coverage_settings.sql"),
	}
}

func coverageDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('COV', 'Coverage', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 select 'COV-' || g, 'COV', g, 'An issue the coverage counts count ' || g, '{"kind":"user","id":"alice"}', 'A'
		 from generate_series(1, 3) g`,
		`select embeddings_enqueue_window('document_block', 'document_block/cov#b' || g, 'A window the coverage counts count ' || g, array['b1'])
		 from generate_series(1, 2) g`,
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
		 values ('COV', 1, 'cov/arch', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (910, 'COV', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id) values ('COV', 'counted', 'Counted', '', 910, 1)`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed the coverage corpus: %v\n%s", err, statement)
		}
	}
	takeUpkeepLaneHold(t, database)
	return database
}

func coverageHold(t *testing.T, database *store.Store, table string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold: %v", err)
	}
	t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
	if _, err := hold.Exec(ctx, "lock table "+table+" in access exclusive mode"); err != nil {
		t.Fatalf("hold %s: %v", table, err)
	}
	return hold
}

func endHold(t *testing.T, hold pgx.Tx) {
	t.Helper()
	if err := hold.Commit(context.Background()); err != nil {
		t.Fatalf("end the hold: %v", err)
	}
}

func requireHeld(t *testing.T, hold pgx.Tx, what string) {
	t.Helper()
	t.Logf("waiting for the server's %s to wait on the hold", what)
	storetest.WaitForLockWaiters(t, hold, 1)
}

type coverageServer struct {
	*dispatchProcess
	host string
}

func (s coverageServer) coverage(t *testing.T) httpAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url("/api/v1/search/coverage"), nil)
	if err != nil {
		t.Fatalf("build the coverage request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+dispatchTestAgentToken)
	if s.host != "" {
		request.Host = s.host
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /api/v1/search/coverage: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the coverage answer: %v", err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: body}
}

func requireCoverageRefused(t *testing.T, server coverageServer, code, mention string) {
	t.Helper()
	answer := server.coverage(t)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer.body, &refusal); err != nil || answer.status != http.StatusServiceUnavailable ||
		refusal.Code != code || refusal.Error == "" || !strings.Contains(refusal.Error, mention) {
		want := "a non-empty error"
		if mention != "" {
			want = fmt.Sprintf("an error naming %q", mention)
		}
		t.Fatalf("the coverage route answers %s, want 503 %s with %s", answer, code, want)
	}
}

func requireHealthy(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if answer := p.send(t, http.MethodGet, "/healthz", "", nil); answer.status != http.StatusOK {
		t.Fatalf("/healthz answers %s, want 200: the server keeps serving", answer)
	}
}

func coverageDifference(t *testing.T, database *store.Store, oracles coverageOracles, report model.SearchCoverage) string {
	t.Helper()
	identity := ""
	if report.Identity != nil {
		identity = *report.Identity
	}
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the snapshot main's statements read: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	differences := statementDifference(t, tx, "mainCoverageQuery", oracles.before, identity, report)
	if _, err := tx.Exec(ctx, oracles.routeSettings); err != nil {
		t.Fatalf("set the settings main ran its route statement under: %v", err)
	}
	differences = append(differences, statementDifference(t, tx, "mainRouteCoverageStatement", oracles.route, identity, report)...)
	return strings.Join(differences, "\n")
}

func statementDifference(t *testing.T, tx pgx.Tx, side, statement, identity string, report model.SearchCoverage) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), statement, identity)
	if err != nil {
		t.Fatalf("run %s: %v", side, err)
	}
	defer rows.Close()
	kinds := map[string]model.SearchCoverageCounts{
		"issue": report.Kinds.Issue, "document_block": report.Kinds.DocumentBlock, "comment_block": report.Kinds.CommentBlock,
		"message_block": report.Kinds.MessageBlock, "ask_part": report.Kinds.AskPart,
	}
	notIndexed := map[string]int64{}
	for _, kind := range report.NotIndexed {
		notIndexed[kind.Kind] = kind.Items
	}
	var differences []string
	for rows.Next() {
		var kind string
		var indexed bool
		var items, current, failed int64
		var oldest *int64
		if err := rows.Scan(&kind, &indexed, &items, &current, &failed, &oldest); err != nil {
			t.Fatalf("read %s: %v", side, err)
		}
		if !indexed {
			if counted, ok := notIndexed[kind]; !ok || counted != items {
				differences = append(differences, fmt.Sprintf("%s: the route counts %d, %s %d", kind, counted, side, items))
			}
			delete(notIndexed, kind)
			continue
		}
		got, ok := kinds[kind]
		ages := got.OldestLackingSeconds == nil && oldest == nil ||
			got.OldestLackingSeconds != nil && oldest != nil && max(*got.OldestLackingSeconds-max(*oldest, 0), max(*oldest, 0)-*got.OldestLackingSeconds) <= 2
		if !ok || got.Items != items || got.Current != current || got.Failed != failed || got.Lacking != items-current-failed || !ages {
			differences = append(differences, fmt.Sprintf("%s: the route answers items %d, current %d, lacking %d, failed %d, oldest %s; %s items %d, current %d, failed %d, oldest %s",
				kind, got.Items, got.Current, got.Lacking, got.Failed, coverageAge(got.OldestLackingSeconds), side, items, current, failed, coverageAge(oldest)))
		}
		delete(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", side, err)
	}
	for kind, got := range kinds {
		if got != (model.SearchCoverageCounts{}) {
			differences = append(differences, fmt.Sprintf("%s: the route answers items %d, current %d, lacking %d, failed %d, oldest %s; %s no row: no item",
				kind, got.Items, got.Current, got.Lacking, got.Failed, coverageAge(got.OldestLackingSeconds), side))
		}
	}
	for kind, counted := range notIndexed {
		differences = append(differences, fmt.Sprintf("%s: the route counts %d, %s no row", kind, counted, side))
	}
	return differences
}

func coverageAge(seconds *int64) string {
	if seconds == nil {
		return "none"
	}
	return fmt.Sprintf("%d s", *seconds)
}

func takeUpkeepLaneHold(t *testing.T, database *store.Store) *duty.Hold {
	t.Helper()
	leases := storetest.RawLeases(t, database.Pool)
	hold, err := duty.TryHold(t.Context(), leases, upkeep.HoldName, uuid.New(), duty.HoldOptions{
		TTL: time.Minute, Renew: 5 * time.Second, Margin: 2 * time.Second,
	})
	if err != nil || hold == nil {
		t.Fatalf("take the search upkeep hold: %v", err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	return hold
}

var upkeepCoveragePaths = []string{"/api/v1/search/coverage", "/api/v2/search-coverage"}

func upkeepCoverageSource(t *testing.T) string {
	t.Helper()
	return readCoverageOracle(t, "head_coverage_query.sql")
}

func TestTheCoverageRoutesAreExactWhileTheUpkeepIsStopped(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
		t.Fatal(err)
	}
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := upkeep.ReserveLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	worker, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(worker, upkeep.Config{Leases: leases})
	}()
	testwait.Eventually(t, "coverage to activate before the server starts", func() bool {
		gate, err := upkeep.ReadGate(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return gate.On
	})
	stop()
	testwait.Receive(t, "the search upkeep worker to stop", done)
	takeUpkeepLaneHold(t, database)

	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	oracle := upkeepCoverageSource(t)
	assert := func() {
		t.Helper()
		for _, path := range upkeepCoveragePaths {
			data := process.call(t, http.MethodGet, path, "", http.StatusOK)
			var report model.SearchCoverage
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			differences := statementDifference(t, tx, "upkeep source", oracle, "", report)
			_ = tx.Rollback(ctx)
			if len(differences) != 0 {
				t.Errorf("%s:\n%s", path, strings.Join(differences, "\n"))
			}
		}
	}
	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"COV","name":"Coverage"}`, http.StatusCreated)
	created := process.call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"COV","title":"An issue with pending marks","spec":"Its initial spec","force":true}`, http.StatusCreated)
	var issue model.Issue
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("issue create returned %s: %v", created, err)
	}
	assert()
	process.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		`{"name":"notes.md","content":"A separate document."}`, http.StatusCreated)
	assert()
	var waiting bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from search_upkeep_marks
		where source = any($1) and source = 'issue_text' and key = $2)`, upkeep.OwnSources, issue.Key).Scan(&waiting); err != nil || !waiting {
		t.Fatalf("the API write's issue mark did not wait for the worker: waiting=%t, %v", waiting, err)
	}
}

func requireCoverageIsMains(t *testing.T, server coverageServer, database *store.Store) {
	t.Helper()
	oracles := readCoverageOracles(t)
	testwait.Until(t, "the route's kept counts to match both of main's statements", func() (string, bool) {
		answer := server.coverage(t)
		if answer.status != http.StatusOK {
			t.Fatalf("the coverage route answers %s, want 200 with the kept counts", answer)
		}
		var report model.SearchCoverage
		if err := json.Unmarshal(answer.body, &report); err != nil {
			t.Fatalf("read the coverage route's answer: %v\n%s", err, answer.body)
		}
		difference := coverageDifference(t, database, oracles, report)
		return difference, difference == ""
	})
}

func filled(t *testing.T, database *store.Store) bool {
	t.Helper()
	var done bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from search_coverage_filled)`).Scan(&done); err != nil {
		t.Fatalf("read search_coverage_filled: %v", err)
	}
	return done
}

var devEmbedderOptions = dispatchOptions{Env: map[string]string{
	"DISPATCH_DEV_SIGNIN":              "1",
	"DISPATCH_DEV_EMBEDDER":            "1",
	"DISPATCH_IDENTITY":                "cookie",
	"DISPATCH_IDENTITY_HEADER_TRUSTED": "",
	"DISPATCH_INSECURE_COOKIE":         "1",
	"DISPATCH_SERVER_URL":              "http://127.0.0.1",
}}

func TestTheServerFillsTheCoverageCountsAfterItListens(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name, host string
		options    dispatchOptions
	}{{"no embedder", "", dispatchOptions{}}, {"the dev embedder", "127.0.0.1", devEmbedderOptions}} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			database := coverageDatabase(t)
			hold := coverageHold(t, database, "components")
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), run.options)
			server := coverageServer{process, run.host}
			process.waitHealthy(t)
			if !process.logged(process.listeningLine(), "since_start_ms=") {
				t.Errorf("the listening line names no since_start_ms:\n%s", process.Output.String())
			}
			requireHeld(t, hold, "fill")
			requireHealthy(t, process)
			requireCoverageRefused(t, server, "SEARCH_COVERAGE_NOT_FILLED", "")
			if process.logged(coverageFilledLine) || filled(t, database) {
				t.Fatal("the fill ended while it was held")
			}

			endHold(t, hold)
			process.awaitLog(t, coverageFilledLine)
			requireCoverageIsMains(t, server, database)
		})
	}
}

func TestAFillCutOffByAStopFillsAgainAtTheNextStart(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	hold := coverageHold(t, database, "components")
	first := startDispatchProcess(t, database.Pool.Config().ConnString())
	first.waitHealthy(t)
	requireHeld(t, hold, "fill")
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	if first.logged(coverageFilledLine) || filled(t, database) {
		t.Fatalf("a fill cut off by a stop recorded its end:\n%s", first.Output.String())
	}
	endHold(t, hold)

	second := startDispatchProcess(t, database.Pool.Config().ConnString())
	second.waitHealthy(t)
	second.awaitLog(t, coverageFilledLine)
	if !filled(t, database) {
		t.Fatal("the next start's fill ended and left done_at unset")
	}
	requireCoverageIsMains(t, coverageServer{dispatchProcess: second}, database)
}

func TestAFilledStartListensBeforeItsRecountEnds(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	if err := embedqueue.FillCoverage(context.Background(), database); err != nil {
		t.Fatalf("fill the counts before the start: %v", err)
	}
	hold := coverageHold(t, database, "components")
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	server := coverageServer{dispatchProcess: process}
	process.waitHealthy(t)
	requireHeld(t, hold, "recount")
	requireHealthy(t, process)
	if answer := server.coverage(t); answer.status != http.StatusOK {
		t.Fatalf("while the recount is held the coverage route answers %s, want 200 with the kept counts", answer)
	}
	if process.logged(coverageRecountedLine) {
		t.Fatal("the recount ended while it was held")
	}

	endHold(t, hold)
	process.awaitLog(t, coverageRecountedLine)
	if process.logged(coverageFilledLine) {
		t.Errorf("a start on filled counts filled them:\n%s", process.Output.String())
	}
	requireCoverageIsMains(t, server, database)
}

const coverageFillTestBackoff = 100 * time.Millisecond

func requireFirstCoverageFillRetry(t *testing.T, process *dispatchProcess) {
	t.Helper()
	line := process.logLines(coverageFillFailedLine)[0]
	retryIn, found := horizontest.Field(line, "retryIn")
	if !found {
		t.Fatalf("the first failed fill logged no retryIn: %s", line)
	}
	retry, err := time.ParseDuration(retryIn)
	if err != nil {
		t.Fatalf("read retryIn from the first failed fill: %v\n%s", err, line)
	}
	if retry > coverageFillTestBackoff {
		t.Fatalf("the first failed fill logged retryIn=%s, want at most %s:\n%s", retry, coverageFillTestBackoff, line)
	}
}

func TestAFailedFillKeepsServingAndRefusesUntilAFillEnds(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	hold := coverageHold(t, database, "components")
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_COVERAGE_FILL_FAILURES": "1",
		"DISPATCH_TEST_COVERAGE_FILL_BACKOFF":  coverageFillTestBackoff.String(),
	}})
	process.waitHealthy(t)
	process.awaitLog(t, coverageFillFailedLine, "fill was made to fail")
	requireFirstCoverageFillRetry(t, process)
	requireHealthy(t, process)
	requireCoverageRefused(t, coverageServer{dispatchProcess: process}, "SEARCH_COVERAGE_NOT_FILLED", "")

	endHold(t, hold)
	process.awaitLog(t, coverageFilledLine)
	requireCoverageIsMains(t, coverageServer{dispatchProcess: process}, database)
}

func TestAFillPastItsTimeoutIsAFailedFill(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	hold := coverageHold(t, database, "components")
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s",
		"DISPATCH_TEST_COVERAGE_FILL_BACKOFF": coverageFillTestBackoff.String(),
	}})
	process.waitHealthy(t)
	process.awaitLog(t, coverageFillFailedLine, "timed_out=true")
	requireFirstCoverageFillRetry(t, process)
	requireHealthy(t, process)
	requireCoverageRefused(t, coverageServer{dispatchProcess: process}, "SEARCH_COVERAGE_NOT_FILLED", "")

	endHold(t, hold)
	process.awaitLog(t, coverageFilledLine)
	requireCoverageIsMains(t, coverageServer{dispatchProcess: process}, database)
}

func TestTheCoverageRouteAnswersFoldBehindPastTheBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := coverageDatabase(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	process.awaitLog(t, coverageFilledLine)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection that holds the counts lock: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtext('search-coverage-counts'))`); err != nil {
		t.Fatalf("hold the counts lock: %v", err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), `select pg_advisory_unlock_all()`) }()
	if _, err := conn.Exec(ctx, `
		insert into search_coverage_deltas (kind, model, matched, dead, items)
		select 'component', '', false, false, case when g = 100001 then 0 when g % 2 = 0 then 1 else -1 end
		from generate_series(1, 100001) g`); err != nil {
		t.Fatalf("leave 100,001 delta rows unfolded: %v", err)
	}
	requireCoverageRefused(t, coverageServer{dispatchProcess: process}, "SEARCH_COVERAGE_FOLD_BEHIND", "100,000")
}

func TestTheCoverageRouteAnswersItsTimeoutAt503(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms",
	}})
	process.waitHealthy(t)
	process.awaitLog(t, coverageFilledLine)
	coverageHold(t, database, "search_coverage_counts")
	requireCoverageRefused(t, coverageServer{dispatchProcess: process}, "SEARCH_COVERAGE_TIMEOUT", "200ms")
}
