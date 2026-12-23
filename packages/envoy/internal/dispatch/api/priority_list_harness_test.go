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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var listingStatements = slices.Concat(listingTextsV1.statements(), listingTextsV2.statements(), priorityPageTexts.statements())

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

func isPriorityListingText(statement string) bool {
	return slices.Contains(priorityPageTexts.statements(), statement)
}

func isPriorityPageText(statement string) bool {
	for _, shapes := range []priorityPageShapes{priorityPageTexts.stored, priorityPageTexts.resolved} {
		if statement == shapes.atOffset || statement == shapes.after {
			return true
		}
	}
	return false
}

func listingRequest(t *testing.T, handler http.Handler, trace *speedTrace, target string) (*httptest.ResponseRecorder, speedStatement) {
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
	listings := slices.DeleteFunc(sent, func(statement speedStatement) bool { return !slices.Contains(listingStatements, statement.sql) })
	if len(listings) != 1 {
		t.Fatalf("%s sent %d listing statements of the %d statements the trace saw, want one", target, len(listings), len(sent))
	}
	return response, listings[0]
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
	store   *store.Store
	trace   *speedTrace
}

func newForcedPlan(t *testing.T, database *store.Store, mode string) forcedPlan {
	t.Helper()
	trace := &speedTrace{}
	handler, served, _, _ := newRegisteredTestServer(t, testServerOptions{
		store: planCacheStore(t, database, mode, 1), tracer: trace, identity: headerIdentity(database),
	})
	return forcedPlan{mode: mode, handler: handler, store: served, trace: trace}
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
	connection, err := p.store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the forced plan's connection: %v", err)
	}
	defer connection.Release()
	var reading forcedPlanReading
	if err := connection.QueryRow(ctx, "select current_setting('jit'), current_setting('plan_cache_mode')").Scan(&reading.jit, &reading.mode); err != nil {
		t.Fatalf("read the connection's settings: %v", err)
	}
	if err := connection.QueryRow(ctx, "select generic_plans, custom_plans from pg_prepared_statements where statement = $1",
		statement.sql).Scan(&reading.generic, &reading.custom); err != nil {
		t.Fatalf("read how the connection planned the listing: %v", err)
	}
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
	connection, err := p.store.Pool.Acquire(context.Background())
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
	var raw []byte
	if err := connection.QueryRow(ctx, "explain (analyze, buffers, serialize, format json) execute forced_plan_statement"+speedLiterals(t, statement.arguments)).Scan(&raw); err != nil {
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

func (r forcedPlanReading) buffers() float64 {
	return r.top.SharedHitBlocks + r.top.SharedReadBlocks
}

func (r forcedPlanReading) widestJoinFilter() (analyzedNode, float64) {
	widest, most := analyzedNode{NodeType: "none"}, 0.0
	for _, node := range r.top.everyNode() {
		if removed := node.Loops * node.RemovedByJoin; removed > most {
			widest, most = node, removed
		}
	}
	return widest, most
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

func statementPrefix(statement string) string {
	for at := range len(statement) {
		switch c := statement[at]; {
		case c == '\'':
			return statement[:at]
		case c == '$' && at+1 < len(statement) && statement[at+1] >= '0' && statement[at+1] <= '9':
			return statement[:at]
		case c >= '0' && c <= '9' && at > 0 && !identifierByte(statement[at-1]):
			return statement[:at]
		case strings.HasPrefix(statement[at:], "true") && standalone(statement, at, at+len("true")),
			strings.HasPrefix(statement[at:], "false") && standalone(statement, at, at+len("false")):
			return statement[:at]
		}
	}
	return statement
}

func listingStatementTime(t *testing.T, database *store.Store, statement string) (int64, float64, bool) {
	t.Helper()
	ctx := context.Background()
	var libraries string
	if err := database.Pool.QueryRow(ctx, "select current_setting('shared_preload_libraries')").Scan(&libraries); err != nil {
		t.Fatalf("read shared_preload_libraries: %v", err)
	}
	if !strings.Contains(libraries, "pg_stat_statements") {
		return 0, 0, false
	}
	if _, err := database.Pool.Exec(ctx, "create extension if not exists pg_stat_statements"); err != nil {
		t.Fatalf("create pg_stat_statements, which the server preloads: %v", err)
	}
	prefix := statementPrefix(statement)
	var calls int64
	var milliseconds float64
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(sum(calls), 0)::bigint, coalesce(sum(total_exec_time), 0)::float8
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and starts_with(query, $1)`,
		prefix).Scan(&calls, &milliseconds); err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	return calls, milliseconds, true
}
