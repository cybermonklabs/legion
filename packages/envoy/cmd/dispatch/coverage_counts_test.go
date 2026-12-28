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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const coverageRecountedLine = `msg="dispatch embedqueue: coverage counts recounted"`

const embedqueueTestdata = "../../internal/dispatch/embedqueue/testdata"

type coverageOracles struct {
	before, route, routeSettings string
}

func readCoverageOracles(t *testing.T) coverageOracles {
	t.Helper()
	read := func(name string) string {
		text, err := os.ReadFile(filepath.Join(embedqueueTestdata, name))
		if err != nil {
			t.Fatalf("read embedqueue's frozen coverage text: %v", err)
		}
		return string(text)
	}
	return coverageOracles{
		before:        read("main_coverage_query.sql"),
		route:         read("main_route_coverage_statement.sql"),
		routeSettings: read("main_route_coverage_settings.sql"),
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

func requireRecountHeld(t *testing.T, hold pgx.Tx) {
	t.Helper()
	t.Log("waiting for the server's recount to wait on the hold")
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
		refusal.Code != code || !strings.Contains(refusal.Error, mention) {
		t.Fatalf("the coverage route answers %s, want 503 %s with an error naming %q", answer, code, mention)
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
			differences = append(differences, fmt.Sprintf("%s: the route answers %+v, %s items %d, current %d, failed %d, oldest %v",
				kind, got, side, items, current, failed, oldest))
		}
		delete(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", side, err)
	}
	for kind, got := range kinds {
		if got != (model.SearchCoverageCounts{}) {
			differences = append(differences, fmt.Sprintf("%s: the route answers %+v, %s no row: no item", kind, got, side))
		}
	}
	for kind, counted := range notIndexed {
		differences = append(differences, fmt.Sprintf("%s: the route counts %d, %s no row", kind, counted, side))
	}
	return differences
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

var devEmbedderOptions = dispatchOptions{Env: map[string]string{
	"DISPATCH_DEV_SIGNIN":              "1",
	"DISPATCH_DEV_EMBEDDER":            "1",
	"DISPATCH_IDENTITY":                "cookie",
	"DISPATCH_IDENTITY_HEADER_TRUSTED": "",
	"DISPATCH_INSECURE_COOKIE":         "1",
	"DISPATCH_SERVER_URL":              "http://127.0.0.1",
}}

func TestAServerListensBeforeItsRecountEnds(t *testing.T) {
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
			requireRecountHeld(t, hold)
			requireHealthy(t, process)
			answer := server.coverage(t)
			var kept model.SearchCoverage
			if err := json.Unmarshal(answer.body, &kept); err != nil || answer.status != http.StatusOK ||
				kept.Kinds.Issue.Items != 3 || kept.Kinds.DocumentBlock.Items != 2 {
				t.Fatalf("while the recount is held the coverage route answers %s, want 200 with the counts the writes kept: 3 issues and 2 document windows", answer)
			}
			if process.logged(coverageRecountedLine) {
				t.Fatal("the recount ended while it was held")
			}

			endHold(t, hold)
			process.awaitLog(t, coverageRecountedLine)
			requireCoverageIsMains(t, server, database)
		})
	}
}

func TestARecountCutOffByAStopRunsAgainAtTheNextStart(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	// With no count kept, only a recount can make the route's counts main's again.
	if _, err := database.Pool.Exec(context.Background(), `truncate search_coverage_counts, search_coverage_deltas`); err != nil {
		t.Fatalf("empty the kept counts: %v", err)
	}
	hold := coverageHold(t, database, "components")
	first := startDispatchProcess(t, database.Pool.Config().ConnString())
	first.waitHealthy(t)
	requireRecountHeld(t, hold)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	if first.logged(coverageRecountedLine) {
		t.Fatalf("a recount cut off by a stop logged its end:\n%s", first.Output.String())
	}
	endHold(t, hold)

	second := startDispatchProcess(t, database.Pool.Config().ConnString())
	second.waitHealthy(t)
	second.awaitLog(t, coverageRecountedLine)
	requireCoverageIsMains(t, coverageServer{dispatchProcess: second}, database)
}

// TestAStartThatWritesNodesListensWhileTablesTheyNameNoRowOfAreHeld: the corpus holds issues that no node names, so the
// start writes their nodes before it listens. Control: a dispatch_lock_graph_inputs that runs each of its lock
// statements for every input keeps the start from listening.
func TestAStartThatWritesNodesListensWhileTablesTheyNameNoRowOfAreHeld(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	coverageHold(t, database, "agent_sessions, check_results, comments, components, handoffs")
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	var written int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from graph_nodes where kind = 'issue' and id like 'COV-%'`).Scan(&written); err != nil {
		t.Fatalf("count the nodes the start wrote: %v", err)
	}
	if written != 3 {
		t.Fatalf("the start wrote the nodes of %d issues, want 3: it listened without the write this test is about", written)
	}
}

func TestTheCoverageRouteAnswersFoldBehindPastTheBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := coverageDatabase(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	process.awaitLog(t, coverageRecountedLine)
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
	process.awaitLog(t, coverageRecountedLine)
	coverageHold(t, database, "search_coverage_counts")
	requireCoverageRefused(t, coverageServer{dispatchProcess: process}, "SEARCH_COVERAGE_TIMEOUT", "200ms")
}
