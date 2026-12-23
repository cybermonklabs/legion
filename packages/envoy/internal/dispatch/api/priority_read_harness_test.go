//go:build !race

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The harness the two readings of the priorities read share (dispatch://INFRA-5791, R1 and R3):
// a server whose pool holds one connection, which runs every statement under a forced plan with
// JIT off, the statements one request sent, each statement's plan on that connection under
// EXPLAIN (ANALYZE, BUFFERS), the plans the connection ran each statement under
// (pg_prepared_statements), and the database's own time for each (pg_stat_statements). Its
// readers are TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan and
// TestThePrioritiesReadKeepsItsPlansWithAProjectNamed.

// prioritiesReadForm is one of the read's two forms: the full read, which the priorities page,
// a priority's own page and the issue page send, and the summary, which the sidebar sends.
// name is how a reading line names it, called how a sentence does.
type prioritiesReadForm struct {
	name, called string
	summary      bool
}

var prioritiesReadForms = []prioritiesReadForm{
	{name: "full", called: "the full read"},
	{name: "summary", called: "the summary", summary: true},
}

// target is the form's request with projects named, as a client sends it.
func (f prioritiesReadForm) target(projects []string) string {
	values := url.Values{}
	for _, project := range projects {
		values.Add("project", project)
	}
	if f.summary {
		values.Set("summary", "true")
	}
	if encoded := values.Encode(); encoded != "" {
		return "/api/v1/priorities?" + encoded
	}
	return "/api/v1/priorities"
}

// prioritiesReadPlan is one of the two plans a connection runs a prepared statement under: the
// generic plan Postgres may keep from a statement's sixth run, and the plan made for the values
// of each run. mode is the plan_cache_mode that forces it.
type prioritiesReadPlan struct {
	name, mode, called string
}

var prioritiesReadPlans = []prioritiesReadPlan{
	{name: "generic", mode: "force_generic_plan", called: "the generic plan"},
	{name: "custom", mode: "force_custom_plan", called: "the plan made for its values"},
}

// prioritiesReadWarmReads is how many times a request is read on a connection before it is
// measured: the first, which names its statements, and nine more. The plan is forced, so they
// warm the caches and choose nothing.
const prioritiesReadWarmReads = 10

// prioritiesReadServer is a server over the corpus whose pool holds one connection, which runs
// every statement under plan: store is that pool, which every read of handler runs on, and trace
// sees what a counted request sends. The connection also runs with
// pg_stat_statements.track_planning on, so the database's time of a read counts the planning a
// plan made for its values pays on every run. calls is pg_stat_statements' count of each query id
// on the database when warm began (prioritiesReadCalls), from which requireUnnamedPlansRun counts
// this server's runs alone.
type prioritiesReadServer struct {
	plan    prioritiesReadPlan
	handler http.Handler
	store   *store.Store
	trace   *speedTrace
	calls   map[int64]int64
}

// newPrioritiesReadServer opens that server over database, whose connections run with JIT off
// (withJITOff), and stops the test unless its connection does and runs plan's mode. The corpus ran
// the fill of priority_members (buildPrioritiesReadCorpus), so the server reads the stored
// membership: it reads the fill's record once and keeps the answer (priorityMembersFilled), which
// a deployment's first read after it starts pays, and this reads it here, before the first counted
// read, so every read counted and timed is the steady state's. It stops the test unless the server
// reads the fill done.
func newPrioritiesReadServer(t *testing.T, database *store.Store, plan prioritiesReadPlan) prioritiesReadServer {
	t.Helper()
	held := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		// One connection for the whole reading: a pool that closed it for its age or its idling
		// would open another with an empty plan cache, under which requirePlansRun would fail.
		config.MaxConnLifetime, config.MaxConnIdleTime = 24*time.Hour, 24*time.Hour
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = plan.mode
		config.ConnConfig.RuntimeParams["pg_stat_statements.track_planning"] = "on"
	})
	trace := &speedTrace{}
	handler, served, _, server := newRegisteredTestServer(t, testServerOptions{store: held, tracer: trace, identity: headerIdentity(database)})
	requireReadCorpusJITOff(t, served, "the one connection the reads under "+plan.called+" run on")
	var mode string
	if err := served.Pool.QueryRow(context.Background(), "show plan_cache_mode").Scan(&mode); err != nil {
		t.Fatalf("show plan_cache_mode on the connection of %s: %v", plan.called, err)
	}
	if mode != plan.mode {
		t.Fatalf("the connection of %s runs plan_cache_mode = %s, want %s", plan.called, mode, plan.mode)
	}
	requirePriorityMembersRead(t, server, true, true, "the corpus under "+plan.called)
	return prioritiesReadServer{plan: plan, handler: handler, store: served, trace: trace, calls: map[int64]int64{}}
}

// counted makes one GET of target as alice on a context the trace counts, holds it to 200 OK,
// and answers the response, every statement the server sent for it, in the order it sent them,
// each with the arguments it was sent with, and the round trips it sent them in, as the trace of
// TestPrioritiesReadSpeed counts them (speedTrace). Every read of the harness sends
// `Dispatch-Trees: 1`, as the dashboard sends every read of the priorities, so each gives every
// description its display tree and its references (readPriorityTrees, readPriorityReferences).
func (s prioritiesReadServer) counted(t *testing.T, target string) (*httptest.ResponseRecorder, []speedStatement, int) {
	t.Helper()
	s.trace.take()
	response := listRead(t, s.handler, target, listReadOptions{counted: true, trees: true})
	if response.Code != http.StatusOK {
		t.Fatalf("read %s under %s: status=%d body=%.300s", target, s.plan.called, response.Code, response.Body.String())
	}
	sent, roundTrips := s.trace.take()
	if len(sent) == 0 {
		t.Fatalf("read %s under %s: the trace saw no statement, so nothing would be read of it", target, s.plan.called)
	}
	return response, sent, roundTrips
}

// read is one GET of target as alice, as the dashboard sends it (counted), held to 200 OK, and
// the time the server took to answer it, from the request's start to the last byte the recorder
// took.
func (s prioritiesReadServer) read(t *testing.T, target string) time.Duration {
	t.Helper()
	began := time.Now()
	response := listRead(t, s.handler, target, listReadOptions{trees: true})
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s under %s: status=%d body=%.300s", target, s.plan.called, response.Code, response.Body.String())
	}
	return took
}

// warm takes pg_stat_statements' counts into calls, then makes one read of target, which reads
// every description's display tree into the process (displayTreeReader.resolve), as a
// deployment's first read after it starts does, then the counted read and the reads after it,
// prioritiesReadWarmReads in all, and answers the counted read's response and what it sent
// (prioritiesRequest).
func (s prioritiesReadServer) warm(t *testing.T, target string) (*httptest.ResponseRecorder, prioritiesRequest) {
	t.Helper()
	clear(s.calls)
	for id, calls := range prioritiesReadCalls(t, s.store) {
		s.calls[id] = calls
	}
	s.read(t, target)
	response, sent, roundTrips := s.counted(t, target)
	for range prioritiesReadWarmReads - 1 {
		s.read(t, target)
	}
	clear(s.calls)
	for id, calls := range prioritiesReadCalls(t, s.store) {
		s.calls[id] = calls
	}
	return response, newPrioritiesRequest(t, sent, roundTrips)
}

// prioritiesRequest is what one counted request of a form sent: every statement, named, in the
// order sent (prioritiesReadStatements); the read's own among them, which the readings time, plan
// and EXPLAIN; the sight gate's resolve beside them, held to exactly one (withoutViewerResolve);
// and the round trips the whole request went in.
type prioritiesRequest struct {
	sent       []prioritiesReadStatement
	own        []prioritiesReadStatement
	resolve    prioritiesReadStatement
	roundTrips int
}

// newPrioritiesRequest names what a counted request sent and parts the read's own statements
// from the gate's resolve, stopping t unless the request sent exactly one resolve.
func newPrioritiesRequest(t *testing.T, sent []speedStatement, roundTrips int) prioritiesRequest {
	t.Helper()
	texts := make([]string, len(sent))
	for index, statement := range sent {
		texts[index] = statement.sql
	}
	withoutViewerResolve(t, texts)
	request := prioritiesRequest{sent: prioritiesReadStatements(sent), roundTrips: roundTrips}
	for _, statement := range request.sent {
		if isViewerResolve(statement.sql) {
			request.resolve = statement
			continue
		}
		request.own = append(request.own, statement)
	}
	return request
}

// requireShape stops t unless the request was the read's own wantOwn statements in wantOwnTrips
// round trips and the gate's one resolve beside them, the whole request held at once so its count
// is every statement it sent; the failure names each statement and which is the resolve.
func (r prioritiesRequest) requireShape(t *testing.T, called string, wantOwn, wantOwnTrips int) {
	t.Helper()
	wantStatements, wantRoundTrips := wantOwn+viewerResolveStatements, wantOwnTrips+viewerResolveRoundTrips
	if len(r.sent) == wantStatements && r.roundTrips == wantRoundTrips {
		return
	}
	named := make([]string, len(r.sent))
	for index, statement := range r.sent {
		named[index] = fmt.Sprintf("%d. %s (%.60s…)", index+1, statement.name, strings.Join(strings.Fields(statement.sql), " "))
	}
	t.Fatalf("%s sends %d statements in %d round trips, want %d in %d, the read's own %d in %d and the sight gate's resolve (access.Resolve) in %d: %s",
		called, len(r.sent), r.roundTrips, wantStatements, wantRoundTrips, wantOwn, wantOwnTrips, viewerResolveRoundTrips,
		strings.Join(named, "; "))
}

// prioritiesReadStatement is one statement a read sent, with the name a line gives it.
type prioritiesReadStatement struct {
	name string
	speedStatement
}

// prioritiesReadStatements names each statement a request sent: the gate's resolve by what sends
// it, and the read's own by the package's own text of each, so a reading says which statement it
// is of; a text that is none of these is named by its place.
func prioritiesReadStatements(sent []speedStatement) []prioritiesReadStatement {
	named := make([]prioritiesReadStatement, 0, len(sent))
	own := 0
	for place, statement := range sent {
		name := fmt.Sprintf("statement %d", place+1)
		switch {
		case isViewerResolve(statement.sql):
			name = "the sight gate's resolve of what the caller sees (access.Resolve)"
		case statement.sql == priorityReadQuery:
			name = "the full statement"
		case statement.sql == prioritySummaryQuery:
			name = "the summary statement"
		case own == 0 && strings.Contains(statement.sql, "from priority_nodes"):
			name = "the live priorities"
		}
		if !isViewerResolve(statement.sql) {
			own++
		}
		named = append(named, prioritiesReadStatement{name: name, speedStatement: statement})
	}
	return named
}

// requirePlansRun stops the test unless the connection ran each statement at least runs times,
// every time under the plan it forces: a reading of a run under another plan is no reading of
// this one. Every statement of the read takes a parameter, so plan_cache_mode decides each of
// its plans. A statement the store sent in a one-trip batch (store.Pool.SendBatchInOneTrip, the
// description references' node loads) is unnamed, so pg_prepared_statements holds no row of it.
// PostgreSQL plans an unnamed statement under the session's plan_cache_mode at each run, so such
// a statement is held to the values the read bound for it, to the connection's mode, and to its
// runs since warm began as pg_stat_statements counts them on this database. A test's servers
// read one after another, so those runs are this server's, on its one connection.
func (s prioritiesReadServer) requirePlansRun(t *testing.T, statements []prioritiesReadStatement, runs int) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range statements {
		var generic, custom int64
		var parameters int
		err := s.store.Pool.QueryRow(ctx,
			`select generic_plans, custom_plans, cardinality(parameter_types) from pg_prepared_statements where statement = $1`,
			statement.sql).Scan(&generic, &custom, &parameters)
		if errors.Is(err, pgx.ErrNoRows) {
			s.requireUnnamedPlansRun(t, statement, runs)
			continue
		}
		if err != nil {
			t.Fatalf("read how the connection of %s planned %s: %v", s.plan.called, statement.name, err)
		}
		ran, other := custom, generic
		if s.plan.mode == "force_generic_plan" {
			ran, other = generic, custom
		}
		if parameters == 0 || ran < int64(runs) || other != 0 {
			t.Fatalf("the connection of %s ran %s (%d parameters) under %d generic and %d custom plans, want all of at least %d runs under %s: the reads were not all on that connection under that plan",
				s.plan.called, statement.name, parameters, generic, custom, runs, s.plan.called)
		}
	}
}

// requireUnnamedPlansRun holds a statement the connection holds no prepared statement of, which
// requirePlansRun takes for one the store sent unnamed, to what it can read of its runs: values
// bound for it, the connection's plan_cache_mode, and at least runs calls of it since warm began.
func (s prioritiesReadServer) requireUnnamedPlansRun(t *testing.T, statement prioritiesReadStatement, runs int) {
	t.Helper()
	if len(statement.arguments) == 0 {
		t.Fatalf("the connection of %s holds no prepared statement of %s, which the read sent with no value bound, so plan_cache_mode does not decide its plan", s.plan.called, statement.name)
	}
	var mode string
	if err := s.store.Pool.QueryRow(context.Background(), "show plan_cache_mode").Scan(&mode); err != nil || mode != s.plan.mode {
		t.Fatalf("the connection of %s ran %s unnamed under plan_cache_mode %q (%v), want %s", s.plan.called, statement.name, mode, err, s.plan.mode)
	}
	ids := prioritiesReadQueryIDs(t, s.store, []prioritiesReadStatement{statement})
	if calls := prioritiesReadStatementTimes(t, s.store, ids)[ids[0]].calls - s.calls[ids[0]]; calls < int64(runs) {
		t.Fatalf("the connection of %s ran %s unnamed %d times since its first read, want at least %d: the read did not send it every time, or its runs count under another query id than EXPLAIN names", s.plan.called, statement.name, calls, runs)
	}
}

// prioritiesStatementPlan is one statement run under EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) on
// a forced plan's connection: its execution and planning times, the shared buffers its top node
// read, hit and read, which count every node below it, the walk's share of both, each part's,
// and the plan.
//
// The walk is priorityMemberTerms' descent from the relations down the parent links: the plan
// of the CTE members_spread, which each form's walking statement holds (priorityReadWalkQuery,
// prioritySummaryWalkQuery) and the statement over the stored membership does not, so a reading
// of the latter says it holds no walk. Its node's time and buffers count every node below it; the
// children term the walk steps through (priorityMemberChildrenCTE) is a CTE beside it, so its one
// scan of issues is counted in the walk's share only where the walk's own scan of the term ran it
// first.
//
// The parts are every subplan of the statement, each CTE and each subquery the select list runs
// once (InitPlan), with its time and shared buffers. A node's counts take in every node below it,
// and a materialized CTE runs inside whichever node first reads it, so a part's counts take in
// those of every CTE it was the first to read.
//
// The event probes are the runs of each scan of events_issue_key_seq_key (newestEventIndex), the
// Actual Loops of every node that names it: the newest event's reads of an event of last_seq.
type prioritiesStatementPlan struct {
	milliseconds, planning float64
	hit, read              float64
	walks                  int
	walkMilliseconds       float64
	walkBuffers            float64
	eventProbes            float64
	parts                  []prioritiesPlanPart
	text                   string
}

// prioritiesPlanPart is one subplan of a statement's plan: its name, the node it begins with, how
// many times it ran, and the time and the shared buffers, hit and read, of it and every node
// below it over those runs.
type prioritiesPlanPart struct {
	name, node            string
	loops                 float64
	milliseconds, buffers float64
}

// partsRead says what each part of the statement took, in the order the plan holds them.
func (p prioritiesStatementPlan) partsRead() string {
	if len(p.parts) == 0 {
		return "no subplan"
	}
	described := make([]string, 0, len(p.parts))
	for _, part := range p.parts {
		described = append(described, fmt.Sprintf("%s (%s, %.0f loops) %.1f ms, %.0f shared buffers",
			part.name, part.node, part.loops, part.milliseconds, part.buffers))
	}
	return strings.Join(described, "; ")
}

func (p prioritiesStatementPlan) buffers() float64 { return p.hit + p.read }

// walk says what the walk took of the statement.
func (p prioritiesStatementPlan) walk() string {
	if p.walks == 0 {
		return "the statement holds no walk"
	}
	return fmt.Sprintf("%d walk of %.1f ms (%.0f%% of %.1f) and %.0f shared buffers (%.0f%% of %.0f)",
		p.walks, p.walkMilliseconds, percentOf(p.walkMilliseconds, p.milliseconds), p.milliseconds,
		p.walkBuffers, percentOf(p.walkBuffers, p.buffers()), p.buffers())
}

// percentOf is part as a percentage of whole, 0 of nothing.
func percentOf(part, whole float64) float64 {
	if whole == 0 {
		return 0
	}
	return 100 * part / whole
}

// explain runs statement on the forced plan's connection under EXPLAIN (ANALYZE, BUFFERS), with
// the arguments it was sent with, prepared so the plan is the one the connection's mode forces,
// and reads its plan. A plan that reads no shared buffer was not read, and stops the test.
func (s prioritiesReadServer) explain(t *testing.T, statement prioritiesReadStatement) prioritiesStatementPlan {
	t.Helper()
	ctx := context.Background()
	connection, err := s.store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection of %s: %v", s.plan.called, err)
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, "prepare priorities_read_statement as "+statement.sql); err != nil {
		t.Fatalf("prepare %s: %v", statement.name, err)
	}
	defer func() {
		if _, err := connection.Exec(ctx, "deallocate priorities_read_statement"); err != nil {
			t.Errorf("deallocate %s: %v", statement.name, err)
		}
	}()
	var raw []byte
	if err := connection.QueryRow(ctx, "explain (analyze, buffers, format json) execute priorities_read_statement"+speedLiterals(t, statement.arguments)).Scan(&raw); err != nil {
		t.Fatalf("explain %s under %s: %v", statement.name, s.plan.called, err)
	}
	var plans []struct {
		Plan          prioritiesPlanNode `json:"Plan"`
		Planning      float64            `json:"Planning Time"`
		ExecutionTime float64            `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the plan of %s under %s: %d plans, %v", statement.name, s.plan.called, len(plans), err)
	}
	top := plans[0].Plan
	reading := prioritiesStatementPlan{
		milliseconds: plans[0].ExecutionTime, planning: plans[0].Planning,
		hit: top.SharedHitBlocks, read: top.SharedReadBlocks,
	}
	var visit func(node prioritiesPlanNode)
	visit = func(node prioritiesPlanNode) {
		if node.SubplanName == newestEventWalkCTE {
			reading.walks++
			reading.walkMilliseconds += node.TotalTime * node.Loops
			reading.walkBuffers += node.SharedHitBlocks + node.SharedReadBlocks
		}
		if node.SubplanName != "" {
			reading.parts = append(reading.parts, prioritiesPlanPart{
				name: node.SubplanName, node: node.NodeType, loops: node.Loops,
				milliseconds: node.TotalTime * node.Loops, buffers: node.SharedHitBlocks + node.SharedReadBlocks,
			})
		}
		if node.IndexName == newestEventIndex {
			reading.eventProbes += node.Loops
		}
		for _, child := range node.Plans {
			visit(child)
		}
	}
	visit(top)
	var text strings.Builder
	top.render(&text, 0)
	reading.text = text.String()
	if reading.buffers() == 0 {
		t.Fatalf("the plan of %s under %s reads no shared buffer: the plan was not read, so nothing was measured:\n%s", statement.name, s.plan.called, reading.text)
	}
	return reading
}

// prioritiesPlanNode is what the readings take of one node of an EXPLAIN (ANALYZE, BUFFERS,
// FORMAT JSON) plan, to say its cost and to draw it as EXPLAIN's text form draws it.
type prioritiesPlanNode struct {
	NodeType         string               `json:"Node Type"`
	Strategy         string               `json:"Strategy"`
	JoinType         string               `json:"Join Type"`
	Relationship     string               `json:"Parent Relationship"`
	SubplanName      string               `json:"Subplan Name"`
	RelationName     string               `json:"Relation Name"`
	Alias            string               `json:"Alias"`
	CTEName          string               `json:"CTE Name"`
	IndexName        string               `json:"Index Name"`
	FunctionName     string               `json:"Function Name"`
	IndexCond        string               `json:"Index Cond"`
	RecheckCond      string               `json:"Recheck Cond"`
	HashCond         string               `json:"Hash Cond"`
	MergeCond        string               `json:"Merge Cond"`
	JoinFilter       string               `json:"Join Filter"`
	Filter           string               `json:"Filter"`
	SortMethod       string               `json:"Sort Method"`
	PlanRows         float64              `json:"Plan Rows"`
	StartupTime      float64              `json:"Actual Startup Time"`
	TotalTime        float64              `json:"Actual Total Time"`
	Rows             float64              `json:"Actual Rows"`
	Loops            float64              `json:"Actual Loops"`
	RemovedByFilter  float64              `json:"Rows Removed by Filter"`
	RemovedByJoin    float64              `json:"Rows Removed by Join Filter"`
	SharedHitBlocks  float64              `json:"Shared Hit Blocks"`
	SharedReadBlocks float64              `json:"Shared Read Blocks"`
	TempReadBlocks   float64              `json:"Temp Read Blocks"`
	TempWritten      float64              `json:"Temp Written Blocks"`
	Plans            []prioritiesPlanNode `json:"Plans"`
}

// render draws node and every node below it, one line each, indented by depth.
func (node prioritiesPlanNode) render(to *strings.Builder, depth int) {
	indent := strings.Repeat("  ", depth)
	label := node.NodeType
	if node.Strategy != "" && node.Strategy != "Plain" {
		label = node.Strategy + " " + label
	}
	if node.JoinType != "" && node.JoinType != "Inner" {
		label += " " + node.JoinType
	}
	if node.IndexName != "" {
		label += " using " + node.IndexName
	}
	switch {
	case node.RelationName != "":
		label += " on " + node.RelationName
		if node.Alias != "" && node.Alias != node.RelationName {
			label += " " + node.Alias
		}
	case node.CTEName != "":
		label += " on " + node.CTEName
	case node.FunctionName != "":
		label += " on " + node.FunctionName
	}
	if node.SubplanName != "" {
		label = "[" + node.Relationship + " " + node.SubplanName + "] " + label
	}
	fmt.Fprintf(to, "%s-> %s (est %.0f rows; actual %.3f..%.3f ms, %.0f rows, %.0f loops; shared hit %.0f read %.0f",
		indent, label, node.PlanRows, node.StartupTime, node.TotalTime, node.Rows, node.Loops, node.SharedHitBlocks, node.SharedReadBlocks)
	if node.TempReadBlocks+node.TempWritten > 0 {
		fmt.Fprintf(to, "; temp read %.0f written %.0f", node.TempReadBlocks, node.TempWritten)
	}
	to.WriteString(")")
	for _, condition := range []struct{ name, value string }{
		{"index", node.IndexCond}, {"recheck", node.RecheckCond}, {"hash", node.HashCond}, {"merge", node.MergeCond},
		{"join filter", node.JoinFilter}, {"filter", node.Filter}, {"sort", node.SortMethod},
	} {
		if condition.value != "" {
			fmt.Fprintf(to, " %s: %s", condition.name, condition.value)
		}
	}
	if node.RemovedByFilter+node.RemovedByJoin > 0 {
		fmt.Fprintf(to, " (removed %.0f by filter, %.0f by join filter)", node.RemovedByFilter, node.RemovedByJoin)
	}
	to.WriteString("\n")
	for _, child := range node.Plans {
		child.render(to, depth+1)
	}
}

// prioritiesStatementTime is one statement's count in pg_stat_statements on the corpus's
// database: its calls and the milliseconds it spent executing and planning over them.
type prioritiesStatementTime struct {
	calls              int64
	executing, planned float64
}

// requirePgStatStatements stops the test unless the server preloads pg_stat_statements, and
// creates the extension in database's database, where the counts the harness reads are kept.
func requirePgStatStatements(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var libraries string
	if err := database.Pool.QueryRow(ctx, "select current_setting('shared_preload_libraries')").Scan(&libraries); err != nil {
		t.Fatalf("read shared_preload_libraries: %v", err)
	}
	if !strings.Contains(libraries, "pg_stat_statements") {
		t.Fatalf("cannot read pg_stat_statements: the server does not preload it (shared_preload_libraries = %q)", libraries)
	}
	if _, err := database.Pool.Exec(ctx, "create extension if not exists pg_stat_statements"); err != nil {
		t.Fatalf("cannot read pg_stat_statements: create the extension, which the server preloads: %v", err)
	}
}

// prioritiesReadCalls is pg_stat_statements' count of every query id on database's database, its
// top-level calls alone.
func prioritiesReadCalls(t *testing.T, database *store.Store) map[int64]int64 {
	t.Helper()
	requirePgStatStatements(t, database)
	rows, err := database.Pool.Query(context.Background(), `
		select queryid, sum(calls)::bigint
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and toplevel and queryid is not null
		group by queryid`)
	if err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	defer rows.Close()
	calls := map[int64]int64{}
	for rows.Next() {
		var id, counted int64
		if err := rows.Scan(&id, &counted); err != nil {
			t.Fatalf("read a row of pg_stat_statements: %v", err)
		}
		calls[id] = counted
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	return calls
}

// prioritiesReadQueryIDs is each statement's query id, the key pg_stat_statements counts it
// under, read as EXPLAIN (GENERIC_PLAN, VERBOSE) names it for the statement's own text. It stops
// the test where the server does not preload pg_stat_statements or EXPLAIN names no id, since the
// database's time of a read could then not be read.
func prioritiesReadQueryIDs(t *testing.T, database *store.Store, statements []prioritiesReadStatement) []int64 {
	t.Helper()
	ctx := context.Background()
	requirePgStatStatements(t, database)
	// The EXPLAIN is sent by the simple protocol, which carries the statement's text and its
	// placeholders as they are, where a prepared EXPLAIN would take them for its own parameters.
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("cannot read the database's time of the read: take a connection: %v", err)
	}
	defer connection.Release()
	ids := make([]int64, 0, len(statements))
	for _, statement := range statements {
		results, err := connection.Conn().PgConn().Exec(ctx, "explain (generic_plan, verbose, format json) "+statement.sql).ReadAll()
		if err != nil || len(results) != 1 || len(results[0].Rows) != 1 {
			t.Fatalf("cannot read the database's time of %s: explain it for its query id: %d results, %v", statement.name, len(results), err)
		}
		raw := results[0].Rows[0][0]
		var plans []struct {
			QueryID *int64 `json:"Query Identifier"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 || plans[0].QueryID == nil {
			t.Fatalf("cannot read the database's time of %s: EXPLAIN (VERBOSE) names no query id for it (%v): %.300s", statement.name, err, raw)
		}
		ids = append(ids, *plans[0].QueryID)
	}
	return ids
}

// prioritiesReadStatementTimes is pg_stat_statements' count of each query id on database's
// database, its top-level calls alone, a statement it holds no row of counting none.
func prioritiesReadStatementTimes(t *testing.T, database *store.Store, ids []int64) map[int64]prioritiesStatementTime {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select queryid, sum(calls)::bigint, sum(total_exec_time)::float8, sum(total_plan_time)::float8
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and toplevel and queryid = any($1::bigint[])
		group by queryid`, ids)
	if err != nil {
		t.Fatalf("cannot read the database's time of the read: read pg_stat_statements: %v", err)
	}
	defer rows.Close()
	times := make(map[int64]prioritiesStatementTime, len(ids))
	for rows.Next() {
		var id int64
		var counted prioritiesStatementTime
		if err := rows.Scan(&id, &counted.calls, &counted.executing, &counted.planned); err != nil {
			t.Fatalf("cannot read the database's time of the read: read a row of pg_stat_statements: %v", err)
		}
		times[id] = counted
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("cannot read the database's time of the read: read pg_stat_statements: %v", err)
	}
	return times
}

// readMilliseconds is d in milliseconds, as the reading lines print a time.
func readMilliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// indentPlan sets a plan's lines off from the line that names it.
func indentPlan(text string) string {
	return "    " + strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n    ")
}
