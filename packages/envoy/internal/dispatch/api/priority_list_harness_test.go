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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var listingStatements = slices.Concat(listingTextsV1.statements(), plainV2KeysTexts(), priorityPageTexts.statements(),
	listingTextsV1Limited.statements(), priorityPageTextsLimited.statements())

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
	for _, shapes := range []listingShapes{texts.walk, texts.resolved} {
		all = append(all, shapes.unpaged, shapes.pinned, shapes.paged, shapes.pinnedPaged)
	}
	return all
}

func (shapes priorityPageShapes) statements() []string {
	return []string{shapes.unpaged, shapes.atOffset, shapes.after}
}

func isPriorityListingText(statement string) bool {
	return slices.Contains(priorityPageTexts.statements(), statement)
}

func isPriorityPageText(statement string) bool {
	return statement == priorityPageTexts.atOffset || statement == priorityPageTexts.after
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

func asRequest(served *server) context.Context {
	return withRequestViewer(served.requestContext(context.Background()), model.BrowserActor("alice"))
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
	milliseconds    float64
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
	var catalogs string
	if err := tx.QueryRow(ctx, "select array_agg(oid order by oid)::text from pg_class where oid < 16384").Scan(&catalogs); err != nil {
		t.Fatalf("name the catalogs: %v", err)
	}
	catalogBlocks := "select sum(pg_stat_get_xact_blocks_fetched(catalogs.relation))::bigint from unnest('" + catalogs + "'::oid[]) as catalogs(relation)"
	message := strings.Join([]string{
		catalogBlocks, catalogBlocks,
		"explain (analyze, buffers, serialize, format json) execute forced_plan_statement" + speedLiterals(t, statement.arguments),
		catalogBlocks,
	}, ";\n")
	const mostSends = 3
	for try := 1; try <= mostSends; try++ {
		sent := fmt.Sprintf("statement under %s (send %d of at most %d)", reading.mode, try, mostSends)
		results, err := tx.Conn().PgConn().Exec(ctx, message).ReadAll()
		if err != nil || len(results) != 4 {
			t.Fatalf("explain the %s: %d results, %v", sent, len(results), err)
		}
		raw := explainMessageValue(t, results[2], sent)
		var plans []explainedPlan
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("read the plan of the %s: %d plans, %v", sent, len(plans), err)
		}
		counted := *reading
		counted.top, counted.milliseconds, counted.plan = plans[0].Plan, plans[0].ExecutionTime, string(raw)
		counted.serialized = plans[0].Serialization.SharedHitBlocks + plans[0].Serialization.SharedReadBlocks
		catalogReads := explainCatalogBlocks(t, results[3], sent) - explainCatalogBlocks(t, results[1], sent)
		t.Logf("the %s reads %.0f blocks and %d of the catalogs", sent, counted.buffers()+counted.serialized, catalogReads)
		if try == 1 || catalogReads == 0 || counted.buffers()+counted.serialized < reading.buffers()+reading.serialized {
			*reading = counted
		}
		if catalogReads == 0 {
			return
		}
	}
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
