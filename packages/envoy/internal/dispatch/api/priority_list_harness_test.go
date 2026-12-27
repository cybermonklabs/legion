package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var listingStatements = slices.Concat(listingTextsV1.statements(), listingTextsV1Limited.statements(), plainV2KeysTexts(), priorityListingStatements)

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

func (texts listingTexts) statements() []string {
	var all []string
	for _, shapes := range []listingShapes{texts.walk, texts.stored, texts.resolved} {
		all = append(all, shapes.unpaged, shapes.pinned, shapes.paged, shapes.pinnedPaged)
	}
	return all
}

func (sources priorityPageSources) statements() []string {
	var all []string
	for _, shapes := range []priorityPageShapes{sources.stored, sources.resolved} {
		all = append(all, shapes.unpaged, shapes.atOffset, shapes.after)
	}
	return all
}

var priorityListingStatements = slices.Concat(priorityPageTexts.statements(), priorityPageTextsLimited.statements())

func isPriorityListingText(statement string) bool {
	return slices.Contains(priorityListingStatements, statement)
}

func isPriorityPageText(statement string) bool {
	for _, sources := range []priorityPageSources{priorityPageTexts, priorityPageTextsLimited} {
		for _, shapes := range []priorityPageShapes{sources.stored, sources.resolved} {
			if statement == shapes.atOffset || statement == shapes.after {
				return true
			}
		}
	}
	return false
}

func listingRequest(t *testing.T, handler http.Handler, trace *speedTrace, target string) (*httptest.ResponseRecorder, speedStatement) {
	t.Helper()
	return requestStatement(t, handler, trace, target, listingStatements)
}

func requestStatement(t *testing.T, handler http.Handler, trace *speedTrace, target string, texts []string) (*httptest.ResponseRecorder, speedStatement) {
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
	matched := slices.DeleteFunc(sent, func(statement speedStatement) bool { return !slices.Contains(texts, statement.sql) })
	if len(matched) != 1 {
		t.Fatalf("%s sent %d of the statements read here of the %d statements the trace saw, want one", target, len(matched), len(sent))
	}
	return response, matched[0]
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

func ownerServer(database *store.Store) *server {
	return &server{deps: Deps{Store: database, System: database}}
}

type forcedPlan struct {
	mode     string
	handler  http.Handler
	requests *store.Pool
	trace    *speedTrace
}

func newForcedPlan(t *testing.T, database *store.Store, mode string) forcedPlan {
	t.Helper()
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: planCacheStore(t, database, mode, 1), tracer: trace, identity: headerIdentity(database),
	})
	return forcedPlan{mode: mode, handler: handler, requests: served.deps.Store.Pool, trace: trace}
}

func (p forcedPlan) connection(ctx context.Context) (*pgxpool.Conn, error) {
	return onlyConnection(ctx, p.requests)
}

// onlyConnection takes the one connection of the request pool requests. Only that connection holds the plans that the
// requests ran under.
func onlyConnection(ctx context.Context, requests *store.Pool) (*pgxpool.Conn, error) {
	idle := requests.AcquireAllIdleForTest(ctx)
	if len(idle) != 1 {
		for _, connection := range idle {
			connection.Release()
		}
		return nil, fmt.Errorf("the request pool has %d idle connections, want its one", len(idle))
	}
	return idle[0], nil
}

// readAsRequest gives tx the request's role and a viewer of every project. The projects are read as the tables' owner,
// since the request role sees none until it has a viewer.
func readAsRequest(ctx context.Context, tx pgx.Tx) error {
	for _, setting := range append([]string{"set local role none"}, requestSettings...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
	}
	return nil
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
	milliseconds    float64
	serialized      float64
	plan            string
	jit, mode       string
	generic, custom int64
}

func (p forcedPlan) explain(t *testing.T, statement speedStatement, runs int) forcedPlanReading {
	t.Helper()
	ctx := context.Background()
	connection, err := p.connection(ctx)
	if err != nil {
		t.Fatalf("take the forced plan's connection: %v", err)
	}
	defer connection.Release()
	var reading forcedPlanReading
	if err := connection.QueryRow(ctx, "select current_setting('jit'), current_setting('plan_cache_mode')").Scan(&reading.jit, &reading.mode); err != nil {
		t.Fatalf("read the connection's settings: %v", err)
	}
	reading.generic, reading.custom = plannedRuns(t, connection, statement)
	ran, other := reading.custom, reading.generic
	if p.mode == "force_generic_plan" {
		ran, other = reading.generic, reading.custom
	}
	if reading.mode != p.mode || ran < int64(runs) || other != 0 {
		t.Fatalf("the connection runs plan_cache_mode = %s and ran the listing under %d generic and %d custom plans, want %s and all of %d runs under the plan it names: the runs were not all on that connection under that plan",
			reading.mode, reading.generic, reading.custom, p.mode, runs)
	}
	analysed(t, connection, statement, &reading)
	if reading.buffers() == 0 {
		t.Fatalf("the listing's plan under %s reads no shared buffer: the plan was not read, so nothing was measured", p.mode)
	}
	return reading
}

func (p forcedPlan) explainPlanted(t *testing.T, statement speedStatement) forcedPlanReading {
	t.Helper()
	connection, err := p.connection(context.Background())
	if err != nil {
		t.Fatalf("take the forced plan's connection: %v", err)
	}
	defer connection.Release()
	reading := forcedPlanReading{mode: p.mode}
	analysed(t, connection, statement, &reading)
	return reading
}

func analysed(t *testing.T, connection *pgxpool.Conn, statement speedStatement, reading *forcedPlanReading) {
	t.Helper()
	ctx := context.Background()
	if _, err := connection.Exec(ctx, "prepare forced_plan_statement as "+statement.sql); err != nil {
		t.Fatalf("prepare the statement: %v", err)
	}
	defer func() {
		if _, err := connection.Exec(ctx, "deallocate forced_plan_statement"); err != nil {
			t.Errorf("deallocate the statement: %v", err)
		}
	}()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the statement's plan: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := readAsRequest(ctx, tx); err != nil {
		t.Fatalf("read the statement's plan as a request: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, serialize, format json) execute forced_plan_statement"+speedLiterals(t, statement.arguments)).Scan(&raw); err != nil {
		t.Fatalf("explain the statement under %s: %v", reading.mode, err)
	}
	var plans []explainedPlan
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the statement's plan under %s: %d plans, %v", reading.mode, len(plans), err)
	}
	reading.top, reading.milliseconds, reading.plan = plans[0].Plan, plans[0].ExecutionTime, string(raw)
	reading.serialized = plans[0].Serialization.SharedHitBlocks + plans[0].Serialization.SharedReadBlocks
}

type explainedPlan struct {
	Plan          analyzedNode `json:"Plan"`
	ExecutionTime float64      `json:"Execution Time"`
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

func (r forcedPlanReading) busiest(n int) string {
	nodes := r.top.everyNode()
	slices.SortStableFunc(nodes, func(a, b analyzedNode) int { return cmp.Compare(b.Loops, a.Loops) })
	named := []string{}
	for _, node := range nodes[:min(n, len(nodes))] {
		named = append(named, fmt.Sprintf("%s (%.0f runs)", node.name(), node.Loops))
	}
	return strings.Join(named, ", ")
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
