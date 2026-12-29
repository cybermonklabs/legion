package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var listingStatements = slices.Concat(listingTextsV1.now.statements(), listingTextsV1.routed.statements(), plainV2KeysTexts(), []string{priorityListings.keys}, priorityPageStatements,
	listingTextsV1Limited.now.statements(), listingTextsV1Limited.routed.statements(), []string{priorityListingsLimited.keys, priorityListingsLimited.atOffset, priorityListingsLimited.after})

var priorityPageStatements = []string{priorityListings.atOffset, priorityListings.after}

var keyedListingCounts = map[string]string{
	listingTextsV1.now.every.keys:  listingTextsV1.now.every.count,
	listingTextsV1.now.every.page:  listingTextsV1.now.every.count,
	listingTextsV1.now.pinned.keys: listingTextsV1.now.pinned.count,
	listingTextsV1.now.pinned.page: listingTextsV1.now.pinned.count,
	priorityListings.keys:          priorityListings.count,
	priorityListings.atOffset:      priorityListings.count,
	priorityListings.after:         priorityListings.count,
}

var listingReadStatements = slices.Concat(listingStatements, slices.Collect(maps.Values(keyedListingCounts)), []string{issueFactsQuery, issueRowsQuery})

func plainV2KeysTexts() []string {
	var texts []string
	for key, text := range v2IssueListBuiltByKey {
		if !key.filters.hasFilter() && !key.count && !key.routes {
			texts = append(texts, text)
		}
	}
	return texts
}

func plainV2CountTexts() []string {
	var texts []string
	for key, text := range v2IssueListBuiltByKey {
		if !key.filters.hasFilter() && key.count {
			texts = append(texts, text)
		}
	}
	return texts
}

func (texts listingTextPair) statements() []string {
	return []string{texts.every.keys, texts.every.page, texts.pinned.keys, texts.pinned.page}
}

func isPriorityPageText(statement string) bool {
	return slices.Contains(priorityPageStatements, statement)
}

func listingRequest(t *testing.T, handler http.Handler, trace *speedTrace, target string) (*httptest.ResponseRecorder, speedStatement) {
	t.Helper()
	return requestStatement(t, handler, trace, target, listingStatements)
}

func listingStatementsSent(t *testing.T, handler http.Handler, trace *speedTrace, target string) (*httptest.ResponseRecorder, []speedStatement) {
	t.Helper()
	return statementsSent(t, handler, trace, target, listingReadStatements)
}

func requestStatement(t *testing.T, handler http.Handler, trace *speedTrace, target string, texts []string) (*httptest.ResponseRecorder, speedStatement) {
	t.Helper()
	response, matched := statementsSent(t, handler, trace, target, texts)
	if len(matched) != 1 {
		t.Fatalf("%s sent %d of the statements read here, want one", target, len(matched))
	}
	return response, matched[0]
}

func statementsSent(t *testing.T, handler http.Handler, trace *speedTrace, target string, texts []string) (*httptest.ResponseRecorder, []speedStatement) {
	t.Helper()
	trace.take()
	request := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%.300s", target, response.Code, response.Body.String())
	}
	sent, _ := trace.take()
	return response, slices.DeleteFunc(sent, func(statement speedStatement) bool { return !slices.Contains(texts, statement.sql) })
}

func newGeneralListingServer(t *testing.T, database *store.Store) (http.Handler, *speedTrace) {
	t.Helper()
	trace := &speedTrace{}
	handler, _, _, general := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	general.priorityPageOff = true
	return handler, trace
}

func archivePriorityMembers(t *testing.T, database *store.Store, priority string, openOnly bool) {
	t.Helper()
	open := ""
	failure := "move three of %s's members outside the lifecycle: %d rows (%v)"
	if openOnly {
		open = " and m.closed_at is null"
		failure = "move three open members of %s outside the lifecycle: %d rows (%v)"
	}
	if tag, err := database.Pool.Exec(context.Background(), `
		update issues set status = 'archived'
		where key in (select m.issue_key from priority_members m
			where m.priority_id = $1`+open+` order by m.issue_key limit 3)`, priority); err != nil || tag.RowsAffected() != 3 {
		t.Fatalf(failure, priority, tag.RowsAffected(), err)
	}
}

func planCacheStore(t *testing.T, database *store.Store, mode string, connections int32) *store.Store {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns = connections, 0
	config.ConnConfig.RuntimeParams["plan_cache_mode"] = mode
	config.ConnConfig.RuntimeParams["jit"] = "off"
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool under plan_cache_mode = %s: %v", mode, err)
	}
	planned := &store.Store{Pool: store.NewPool(opened)}
	testcleanup.Add(t, planned.Pool.Close)
	return planned
}

type forcedPlan struct {
	mode    string
	handler http.Handler
	server  *server
	trace   *speedTrace
}

func newForcedPlan(t *testing.T, database *store.Store, mode string) forcedPlan {
	t.Helper()
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: planCacheStore(t, database, mode, 1), tracer: trace, identity: headerIdentity(database),
	})
	return forcedPlan{mode: mode, handler: handler, server: served, trace: trace}
}

func asRequest(served *server) context.Context { return asRequestOf(served, "alice") }

func asRequestOf(served *server, login string) context.Context {
	return withRequestViewer(served.requestContext(context.Background()), model.BrowserActor(login))
}

func beginAsRequest(served *server) (pgx.Tx, error) {
	return served.deps.Store.Pool.Begin(asRequest(served))
}

func requestBackend(t *testing.T, served *server) uint32 {
	t.Helper()
	tx, err := beginAsRequest(served)
	if err != nil {
		t.Fatalf("begin on the one connection the server's requests run on: %v", err)
	}
	backend := tx.Conn().PgConn().PID()
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatalf("give the one connection the server's requests run on back: %v", err)
	}
	return backend
}

func (p forcedPlan) read(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, p.handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s under %s: status=%d body=%.300s", target, p.mode, response.Code, response.Body.String())
	}
	return response
}

type forcedPlanReading struct {
	top             analyzedNode
	serialized      float64
	plan            string
	jit, mode       string
	generic, custom int64
}

func (p forcedPlan) explain(t *testing.T, statement speedStatement, runs int) forcedPlanReading {
	t.Helper()
	ctx := context.Background()
	tx, err := beginAsRequest(p.server)
	if err != nil {
		t.Fatalf("begin on the one connection the forced plan's requests run on: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var reading forcedPlanReading
	if err := tx.QueryRow(ctx, "select current_setting('jit'), current_setting('plan_cache_mode')").Scan(&reading.jit, &reading.mode); err != nil {
		t.Fatalf("read the connection's settings: %v", err)
	}
	reading.generic, reading.custom = plannedRuns(t, tx, statement)
	ran, other := reading.custom, reading.generic
	if p.mode == "force_generic_plan" {
		ran, other = reading.generic, reading.custom
	}
	if reading.mode != p.mode || ran < int64(runs) || other != 0 {
		t.Fatalf("the connection runs plan_cache_mode = %s and ran the listing under %d generic and %d custom plans, want %s and all of %d runs under the plan it names: the runs were not all on that connection under that plan",
			reading.mode, reading.generic, reading.custom, p.mode, runs)
	}
	analysed(t, tx, statement, &reading)
	if reading.buffers() == 0 {
		t.Fatalf("the listing's plan under %s reads no shared buffer: the plan was not read, so nothing was measured", p.mode)
	}
	return reading
}

func (p forcedPlan) explainPlanted(t *testing.T, statement speedStatement) forcedPlanReading {
	t.Helper()
	tx, err := beginAsRequest(p.server)
	if err != nil {
		t.Fatalf("begin on the one connection the forced plan's requests run on: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	reading := forcedPlanReading{mode: p.mode}
	analysed(t, tx, statement, &reading)
	return reading
}

func analysed(t *testing.T, tx pgx.Tx, statement speedStatement, reading *forcedPlanReading) {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, "prepare forced_plan_statement as "+statement.sql); err != nil {
		t.Fatalf("prepare the statement: %v", err)
	}
	defer func() {
		if _, err := tx.Exec(ctx, "deallocate forced_plan_statement"); err != nil {
			t.Errorf("deallocate the statement: %v", err)
		}
	}()
	var raw []byte
	const afterTheCatalogReads = 2
	for range afterTheCatalogReads {
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, serialize, format json) execute forced_plan_statement"+speedLiterals(t, statement.arguments)).Scan(&raw); err != nil {
			t.Fatalf("explain the statement under %s: %v", reading.mode, err)
		}
	}
	var plans []explainedPlan
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the statement's plan under %s: %d plans, %v", reading.mode, len(plans), err)
	}
	reading.top, reading.plan = plans[0].Plan, string(raw)
	reading.serialized = plans[0].Serialization.SharedHitBlocks + plans[0].Serialization.SharedReadBlocks
}

type explainedPlan struct {
	Plan          analyzedNode `json:"Plan"`
	Serialization struct {
		SharedHitBlocks  float64 `json:"Shared Hit Blocks"`
		SharedReadBlocks float64 `json:"Shared Read Blocks"`
	} `json:"Serialization"`
}

func plannedRuns(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, statement speedStatement) (generic, custom int64) {
	t.Helper()
	if err := q.QueryRow(context.Background(), "select generic_plans, custom_plans from pg_prepared_statements where statement = $1",
		statement.sent).Scan(&generic, &custom); err != nil {
		t.Fatalf("read how the connection planned the listing: %v", err)
	}
	return generic, custom
}

func (r forcedPlanReading) buffers() float64 {
	return r.top.SharedHitBlocks + r.top.SharedReadBlocks
}

const warmReads = 10

func (p forcedPlan) warm(t *testing.T, target string, began time.Time, budget time.Duration) int {
	t.Helper()
	made := 1
	for ; made < warmReads && time.Since(began) < budget; made++ {
		p.read(t, target)
	}
	return made
}
