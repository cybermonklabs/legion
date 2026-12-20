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

// The harness the listing's tests share: the request that reads back the listing statement it
// sent, a server whose one connection runs every statement under a forced plan, and that
// statement's plan and counts on that connection. Its readers are
// TestAPriorityListAnswersWithinItsBoundOnEveryPlan,
// TestTheListsBoundFailsAPlanThatScansEveryIssue,
// TestTheListsBufferBoundFailsEachPlantedRead,
// TestAPriorityListAnswersWhileAWriterHoldsItsTables,
// TestAPriorityListAnswersAsTheMergeBaseAnswers,
// TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheResolvedFill,
// TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheFill,
// TestAPriorityListAnswersAlikeWhileTheResolvedFillRuns,
// TestAPriorityListStatementPrefixStopsAtTheFirstParameterOrConstant,
// TestNoListingRequestReadsMoreOnTheGenericPlan and TestNoListingShapeReadsMoreThanMainsText, and
// TestListIssuesOrderMatchesEnUSOnKeysAndRanksThatSortApart.

// listingStatements are the statement texts the issue listings of the present send: /api/v1's
// twelve (listingTextsV1), the four shapes walked, as read from priority_members (the stored texts,
// which the server sends once that fill is done, and only for a request that names an `advances`
// key), and as read from priority_members and issue_resolved (the resolved texts, which it sends in
// their place once the fill of issue_resolved is done too); the keys read of each plain GET
// /api/v2/issues page (issuePlainListingV2Query), the one statement of such a page that reads the
// list its filters keep, which the page's count and the read of its items' summaries follow in its
// transaction; and the six of a listing of one priority's issues (priorityPageTexts): the complete
// listing and the two page starts of each source, once the membership, fields and order fills are
// done.
var listingStatements = slices.Concat(listingTextsV1.statements(), plainV2KeysTexts(), priorityPageTexts.statements())

// plainV2KeysTexts are the keys texts of the plain /api/v2 set the builder writes.
func plainV2KeysTexts() []string {
	var texts []string
	for key, text := range v2IssueListBuiltByKey {
		if !key.filters.hasFilter() && !key.count && !key.routes {
			texts = append(texts, text)
		}
	}
	return texts
}

// plainV2CountTexts are the count texts of the plain /api/v2 set the builder writes: the count a
// page that does not count beside its keys sends after them in its transaction, as a pinned page,
// a page past the end and a page in another order than the status order do.
func plainV2CountTexts() []string {
	var texts []string
	for key, text := range v2IssueListBuiltByKey {
		if !key.filters.hasFilter() && key.count {
			texts = append(texts, text)
		}
	}
	return texts
}

// statements are texts' twelve texts, the four shapes of each source.
func (texts listingTexts) statements() []string {
	var all []string
	for _, shapes := range []listingShapes{texts.walk, texts.stored, texts.resolved} {
		all = append(all, shapes.unpaged, shapes.pinned, shapes.paged, shapes.pinnedPaged)
	}
	return all
}

// statements are sources' six texts, the complete listing and the two page starts of each source.
func (sources priorityPageSources) statements() []string {
	var all []string
	for _, shapes := range []priorityPageShapes{sources.stored, sources.resolved} {
		all = append(all, shapes.unpaged, shapes.atOffset, shapes.after)
	}
	return all
}

// isPriorityListingText answers whether statement is one of the indexed single-priority listing
// texts (priorityPageTexts), complete or paged, which scanPriorityPage reads.
func isPriorityListingText(statement string) bool {
	return slices.Contains(priorityPageTexts.statements(), statement)
}

// isPriorityPageText answers whether statement is an offset or cursor page of one priority.
func isPriorityPageText(statement string) bool {
	for _, shapes := range []priorityPageShapes{priorityPageTexts.stored, priorityPageTexts.resolved} {
		if statement == shapes.atOffset || statement == shapes.after {
			return true
		}
	}
	return false
}

// listingRequest makes one GET of target as alice on a context trace counts, holds it to 200 OK,
// and answers the response and the one listing statement the server sent for it, with the
// arguments it sent: a request that sent none, or more than one, stops the test. A listing is
// either a bare statement or, for a streamed read, the `declare` whose query is one of
// listingStatements (speedStatement): the fetches that follow it read the rows of that one
// statement, and are no listing of their own.
func listingRequest(t *testing.T, handler http.Handler, trace *speedTrace, target string) (*httptest.ResponseRecorder, speedStatement) {
	t.Helper()
	return requestStatement(t, handler, trace, target, listingStatements)
}

// requestStatement is listingRequest for the one statement of texts the server sent for target.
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

// newGeneralListingServer keeps every request on the general listing statement.
func newGeneralListingServer(t *testing.T, database *store.Store) (http.Handler, *speedTrace) {
	t.Helper()
	trace := &speedTrace{}
	handler, _, _, general := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	general.priorityPageOff = true
	return handler, trace
}

// archivePriorityMembers gives three members a status outside the lifecycle.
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

// planCacheStore opens a pool of at most connections on database whose every connection runs
// under plan_cache_mode = mode with JIT off, as production's Cloud SQL runs, closed when t ends.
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

// forcedPlan is a server over database whose pool holds one connection, which runs every
// statement under plan_cache_mode = mode: store is the server's own pool, the one connection
// every read of handler runs on, and trace sees what a counted request sends.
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

// read is one GET of target as alice, held to 200 OK.
func (p forcedPlan) read(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, p.handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s under %s: status=%d body=%.300s", target, p.mode, response.Code, response.Body.String())
	}
	return response
}

// forcedPlanReading is one statement read under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE, FORMAT
// JSON) on the forced plan's connection: the plan's top node, its execution time and its text, the
// shared buffers sending its rows took (serialized: the TOAST of every column it returns, which no
// plan node counts, since a node passes a TOASTed value on without reading it), the connection's
// jit and plan_cache_mode, and how many runs of the statement the connection has planned of each
// kind.
type forcedPlanReading struct {
	top             analyzedNode
	milliseconds    float64
	serialized      float64
	plan            string
	jit, mode       string
	generic, custom int64
}

// explain reads statement's plan on the forced plan's connection, with the arguments it was sent
// with, and stops the test unless the connection ran it at least runs times, every time under the
// plan it forces: a reading of another plan or of another connection is no reading of this one.
// The counters are read for the text the server sent (statement.sent, the `declare` of a streamed
// listing, which is what pg_prepared_statements holds), and the plan for the query inside it
// (statement.sql), which is prepared and explained as a statement of its own.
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

// explainPlanted reads statement's plan on the forced plan's connection, as explain does, for a
// statement no request sends, so with no count of the runs the connection made of it.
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

// analysed runs statement on connection as a prepared statement, with its arguments, under
// EXPLAIN (ANALYZE, BUFFERS, SERIALIZE, FORMAT JSON), and fills reading's plan, its execution
// time and the shared buffers sending its rows read. It is the one reading of a plan every caller
// takes, so a control and the arm it controls measure the same way.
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

// explainedPlan is one plan of EXPLAIN (ANALYZE, BUFFERS, SERIALIZE, FORMAT JSON).
type explainedPlan struct {
	Plan          analyzedNode `json:"Plan"`
	ExecutionTime float64      `json:"Execution Time"`
	Serialization struct {
		SharedHitBlocks  float64 `json:"Shared Hit Blocks"`
		SharedReadBlocks float64 `json:"Shared Read Blocks"`
	} `json:"Serialization"`
}

// plannedRuns answers how many runs of statement the session q reads in planned under a generic
// plan and how many under a plan made for their values, by the text the server sent
// (statement.sent), which is what pg_prepared_statements holds.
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

// buffers is the shared buffers the whole plan accessed, hit and read: the top node's, which
// counts every node below it.
func (r forcedPlanReading) buffers() float64 {
	return r.top.SharedHitBlocks + r.top.SharedReadBlocks
}

// widestJoinFilter is the node that threw away the most rows by its join filter over all its
// runs, and how many, as speedWork counts a node's rows: the loop of a plan that joins every
// issue to a term it reads whole.
func (r forcedPlanReading) widestJoinFilter() (analyzedNode, float64) {
	widest, most := analyzedNode{NodeType: "none"}, 0.0
	for _, node := range r.top.everyNode() {
		if removed := node.Loops * node.RemovedByJoin; removed > most {
			widest, most = node, removed
		}
	}
	return widest, most
}

// busiest names the n nodes of the plan that ran the most times, with how often.
func (r forcedPlanReading) busiest(n int) string {
	nodes := r.top.everyNode()
	slices.SortStableFunc(nodes, func(a, b analyzedNode) int { return cmp.Compare(b.Loops, a.Loops) })
	named := []string{}
	for _, node := range nodes[:min(n, len(nodes))] {
		named = append(named, fmt.Sprintf("%s (%.0f runs)", node.name(), node.Loops))
	}
	return strings.Join(named, ", ")
}

// warmReads is how many times a forced plan's statement runs before it is read: the first
// request, which names the statement, and nine more. The plan is forced, so they warm the caches
// and choose nothing.
const warmReads = 10

// warm makes the reads that follow the first request, up to warmReads in all, stopping once
// budget has passed since began: a read that takes that long is already the fault being read.
func (p forcedPlan) warm(t *testing.T, target string, began time.Time, budget time.Duration) int {
	t.Helper()
	made := 1
	for ; made < warmReads && time.Since(began) < budget; made++ {
		p.read(t, target)
	}
	return made
}

// statementPrefix is statement's text up to its first parameter or constant: a `$` before a digit,
// a quote, a digit that starts a number rather than continuing a name (`t1`), or a standalone
// `true` or `false`, which pg_stat_statements numbers as it numbers a parameter.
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

// TestAPriorityListStatementPrefixStopsAtTheFirstParameterOrConstant holds statementPrefix to the
// first thing pg_stat_statements numbers: a parameter, a quoted or a numeric constant, and a
// standalone `true` or `false`, but not those letters inside a longer name.
func TestAPriorityListStatementPrefixStopsAtTheFirstParameterOrConstant(t *testing.T) {
	t.Parallel()
	for _, check := range []struct{ statement, want string }{
		{"select a from t1 where b = any($11::text[])", "select a from t1 where b = any("},
		{"select a from t where b = 'x'", "select a from t where b = "},
		{"select a from t limit 5", "select a from t limit "},
		{"select true as named from t", "select "},
		{"select m.key, false from m", "select m.key, "},
		{"select (true)", "select ("},
		{"select a from t where not b = true", "select a from t where not b = "},
		{"select istrue, untrue, true_value, falsey, is_false from t", "select istrue, untrue, true_value, falsey, is_false from t"},
	} {
		if got := statementPrefix(check.statement); got != check.want {
			t.Errorf("statementPrefix(%q) = %q, want %q", check.statement, got, check.want)
		}
	}
}

// listingStatementTime is statement's calls and total execution time in database, as
// pg_stat_statements counts them, and false where the server does not preload it. The view holds
// a statement's text with its parameters and constants numbered anew in the order they appear
// (PostgreSQL 18 holds the listing's `any($11::text[])` as `any($1::text[])`), so it is found by
// its text up to its first parameter or constant (statementPrefix). Every listing text starts
// that way, the speed test's among them, so a reading is the difference of two calls around one
// request's reads, which its caller holds to the number of reads it made.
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
