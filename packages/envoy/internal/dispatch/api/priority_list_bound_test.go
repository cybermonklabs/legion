//go:build !race

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// What a priority's issue list is held to, from R1 of dispatch://INFRA-5609: 9 of 10 reads within
// 200 ms, read 200 times on one connection after ten reads that warm it. The condition is held in
// three arms, none of which a machine's load decides: the CPU time the server and its database
// spend on each read (the CPU arm, priorityListRead), the pages each read touches against its
// plan's shape (the buffer arm, priorityListShapes), and a read that still answers while a writer
// holds its tables (the lock arm, TestAPriorityListAnswersWhileAWriterHoldsItsTables). The race
// detector stretches CPU time, so this file is out of the race build, and
// //packages/envoy/internal/dispatch/api:api_alone_test runs it, alone, in the plain build
// (go_name_lists.py holds that a plain target runs it).
const (
	priorityListBound    = 200 * time.Millisecond
	priorityListReads    = 200
	priorityListPage     = 50
	priorityListQuantile = 0.9
)

// priorityListRequest is one of the requests R1 holds: the list with no `limit`, as the
// priorities page and a priority's own page send it, which runs the unpaged statement; the same
// list of open work alone (`&open=true`), which runs the unpaged statement too; the list's first
// page of 50, which runs the paged one; and that first page as GET /api/v2/issues answers it
// (v2), which runs the paged statement of /api/v2 (listingTextsV2.walk.paged), a text no /api/v1
// request sends, and answers its page in the /api/v2 envelope.
type priorityListRequest struct {
	name  string
	query string
	paged bool
	v2    bool
	// answers is how many issues the request answers: the list's length, or a page's total.
	answers int
}

var priorityListRequests = []priorityListRequest{
	{name: "the list", answers: listCorpusLargest},
	{name: "the open list", query: "&open=true", answers: listCorpusLargestOpen},
	{name: "a page of 50", query: fmt.Sprintf("&limit=%d", priorityListPage), paged: true, answers: listCorpusLargest},
	{name: "a page of 50 on /api/v2", query: fmt.Sprintf("&limit=%d", priorityListPage), paged: true, v2: true, answers: listCorpusLargest},
}

// TestAPriorityListAnswersWithinItsBoundOnEveryPlan holds GET /api/v1/issues?advances=<the
// largest priority>, as the priorities page and a priority's own page send it with no `limit`,
// the same request for open work alone (`&open=true`), the first request's first page of 50, and
// that page as GET /api/v2/issues answers it, to 200 ms at the 90th percentile under each of the
// two plans a connection runs a statement with (speedCustomPlans): the generic plan every run
// after the fifth may take, and the plan made for its arguments. Each plan is forced on the
// connection (newForcedPlan), so the plan measured is the one named whatever Postgres would
// choose, and the connection runs with JIT off, as production's Cloud SQL does. The corpus is
// production's counts (seedListCorpus), whose largest priority holds listCorpusLargest issues,
// listCorpusLargestOpen of them open, so the open list reads fewer rows than the list, as
// production's 989 open of 2,210 do.
//
// Each request's answer is held first; then its buffer arm, the pages its plan touches against
// the request's shape (bufferViolations), and its CPU arm: each read is held to the CPU time it
// costs, as the server answers it, sign-in and encoding included, on a server whose pool holds one
// connection: the CPU time of this process, which serves it, and that of the database backend of
// that connection, which runs its statement (forcedPlan.backendCPU). A read's wall time also
// counts every moment a loaded machine leaves either process off a core, which no plan or code of
// the read decides; its CPU time leaves that out, and still holds the plan R1 was written against,
// whose loop over every issue costs the backend seconds of CPU. The CPU arm runs only where the
// kernel counts a thread's CPU time as time it ran (cpuArmStops). The connection is held to having
// run every read under the plan named (forcedPlan.explain). The test prints each request's p50 and
// p90 on each plan, of CPU and of wall time, the database's time for each read where the server
// preloads pg_stat_statements, and the plan itself, run under EXPLAIN (ANALYZE, BUFFERS).
//
// A plan that cannot meet the bound is not read out to the end: once more reads are over it than
// the 90th percentile allows of 200, the percentile is over it whatever the rest read, and the
// test stops there and names the plan's widest join filter.
func TestAPriorityListAnswersWithinItsBoundOnEveryPlan(t *testing.T) {
	// Not parallel: a read's CPU time counts every goroutine of this process, so it holds only while
	// no other test of the package runs beside it.
	corpus := seedListCorpus(t)
	t.Log(corpus.String())
	for _, plan := range []struct{ name, mode string }{
		{"the generic plan", "force_generic_plan"},
		{"the plan made for its arguments", "force_custom_plan"},
	} {
		t.Run(plan.name, func(t *testing.T) {
			forced := newForcedPlan(t, corpus.database, plan.mode)
			for _, request := range priorityListRequests {
				t.Run(request.name, func(t *testing.T) {
					target := request.target(corpus)
					// What the read answers, before any read is measured: a measure of a wrong answer
					// is worth nothing.
					answer, statement := listingRequest(t, forced.handler, forced.trace, target)
					request.listed(t, target, answer)
					t.Run("buffers", func(t *testing.T) {
						warmed := forced.warm(t, target, time.Now(), time.Hour)
						reading := forced.explain(t, statement, warmed)
						if over := corpus.bufferViolations(t, reading, request.shape(plan.mode), request.rows()); len(over) != 0 {
							t.Errorf("%s under %s reads more than its shape allows:\n%s\nthe plan, EXPLAIN (ANALYZE, BUFFERS):\n%s",
								request.name, plan.name, strings.Join(over, "\n"), reading.plan)
						}
					})
					t.Run("CPU", func(t *testing.T) {
						cpuArmStops(t)
						measurePriorityList(t, corpus, forced, request, statement, plan.name)
					})
				})
			}
		})
	}
}

// target is the request's URL for the largest priority of corpus.
func (request priorityListRequest) target(corpus listCorpus) string {
	if request.v2 {
		return "/api/v2/issues?advances=" + corpus.priorities[0] + request.query
	}
	return "/api/v1/issues?advances=" + corpus.priorities[0] + request.query
}

// listed holds answer, the request's answer to target, to the issues the request answers, and
// returns the issues it lists: the list, or the page's.
func (request priorityListRequest) listed(t *testing.T, target string, answer *httptest.ResponseRecorder) []model.IssueSummary {
	t.Helper()
	switch {
	case request.v2:
		listed := decodeBody[page[model.IssueSummary]](t, answer)
		if len(listed.Items) != priorityListPage || listed.Total != request.answers {
			t.Fatalf("%s answers %d issues of %d, want %d of %d", target, len(listed.Items), listed.Total, priorityListPage, request.answers)
		}
		return listed.Items
	case request.paged:
		page := decodeBody[model.IssueSummaryPage](t, answer)
		if len(page.Issues) != priorityListPage || page.Total != request.answers {
			t.Fatalf("%s answers %d issues of %d, want %d of %d", target, len(page.Issues), page.Total, priorityListPage, request.answers)
		}
		return page.Issues
	}
	issues := decodeBody[[]model.IssueSummary](t, answer)
	if len(issues) != request.answers {
		t.Fatalf("%s answers %d issues, want %d", target, len(issues), request.answers)
	}
	return issues
}

// cpuArmStops stops the CPU arm of the bound where this machine cannot give a read's CPU time as
// the time its threads ran: where the kernel shows no thread's scheduler clocks
// (/proc/thread-self/schedstat). gVisor shows none, and it counts the time the host keeps a
// thread off a CPU as that thread's CPU time, so there a read's CPU time rises with the
// machine's load as its wall time does. On GitHub Actions, whose runners give the clocks, the arm
// fails instead (testdb.SkipOutsideCI); legion-remote-test's native classes give them too.
func cpuArmStops(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/thread-self/schedstat"); err != nil {
		testdb.SkipOutsideCI(t, "the CPU arm of the priority list's bound reads each read's CPU time, and this machine shows no /proc/thread-self/schedstat (%v): gVisor shows none, and counts the time the host keeps a thread off a CPU as CPU time, so a read's CPU time there rises with the machine's load; it runs on GitHub Actions and on legion-remote-test's native class (--class build-nosandbox-spot)", err)
	}
}

// The planted defect of the bound's CPU arm: a plan that reads the same rows the slow way costs
// more CPU than the bound allows, so the reading can fail, and what it fails on is the plan rather
// than the machine. The planner of the forced plan's one connection is left no index and no join
// but the nested loop (enable_indexscan, enable_bitmapscan, enable_indexonlyscan, enable_hashjoin
// and enable_mergejoin off, the planner settings a session may set), which is R1's own fault: a
// loop over every issue for each row it joins, which costs the backend seconds of CPU on any
// machine. (With the indexes alone off, the plan sorts and hashes, and a fast machine reads it
// within the bound: 179 to 183 ms at the 90th percentile on n4d.) The same reads, measured the
// same way, must be over the bound at the 90th percentile. It stops where the arm does
// (cpuArmStops).
func TestTheListsBoundFailsAPlanThatScansEveryIssue(t *testing.T) {
	// Not parallel, for the reason the bound's own test is not.
	cpuArmStops(t)
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	connection, err := forced.store.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the forced plan's one connection: %v", err)
	}
	for _, setting := range []string{"enable_indexscan", "enable_bitmapscan", "enable_indexonlyscan", "enable_hashjoin", "enable_mergejoin"} {
		if _, err := connection.Exec(context.Background(), "set "+setting+" = off"); err != nil {
			connection.Release()
			t.Fatalf("set %s off on the forced plan's connection: %v", setting, err)
		}
	}
	connection.Release()

	target := "/api/v1/issues?advances=" + corpus.priorities[0]
	forced.read(t, target)
	// As many reads as it takes for the 90th percentile to pass the bound; a plan this slow passes
	// it in the first.
	reads := make([]priorityListRead, 0, priorityListReads)
	reads = append(reads, forced.timedRead(t, target))
	for len(reads) < priorityListReads &&
		priorityListQuantiles(reads, func(read priorityListRead) time.Duration { return read.cpu })[1] <= priorityListBound {
		reads = append(reads, forced.timedRead(t, target))
	}
	cpu := priorityListQuantiles(reads, func(read priorityListRead) time.Duration { return read.cpu })
	t.Logf("with no index and no join but the nested loop, %d reads of %s cost CPU p50 %s, p90 %s", len(reads), target,
		cpu[0].Round(10*time.Microsecond), cpu[1].Round(10*time.Microsecond))
	if cpu[1] <= priorityListBound {
		t.Errorf("a plan that scans every issue costs %s of CPU at the 90th percentile, within the bound of %s: the bound's reading cannot fail, so it says nothing about the plan",
			cpu[1].Round(time.Millisecond), priorityListBound)
	}
}

// measurePriorityList reads one request of the largest priority's list on the forced plan, whose
// answer the caller has held, and holds its CPU time to the bound.
func measurePriorityList(t *testing.T, corpus listCorpus, forced forcedPlan, request priorityListRequest, statement speedStatement, name string) {
	t.Helper()
	target := request.target(corpus)
	described := request.name + " under " + name
	warmed := forced.warm(t, target, time.Now(), time.Hour)

	// Once more reads than this are over the bound, the 90th percentile of 200 is over it too.
	allowedOver := priorityListReads - int(math.Ceil(priorityListQuantile*priorityListReads))
	callsBefore, msBefore, counted := listingStatementTime(t, corpus.database, statement.sql)
	reads := make([]priorityListRead, 0, priorityListReads)
	over := 0
	for len(reads) < priorityListReads && over <= allowedOver {
		read := forced.timedRead(t, target)
		reads = append(reads, read)
		if read.cpu > priorityListBound {
			over++
		}
	}
	// Where the server preloads pg_stat_statements, it must count every read: a count of none
	// means the reading looked at no statement, and the time it prints would be no time at all.
	database := "not read: the server does not preload pg_stat_statements"
	if callsAfter, msAfter, _ := listingStatementTime(t, corpus.database, statement.sql); counted {
		calls := callsAfter - callsBefore
		if calls != int64(len(reads)) {
			t.Fatalf("pg_stat_statements counted %d calls of the listing for %d reads: its text up to the first constant, %q, names no statement it holds",
				calls, len(reads), statementPrefix(statement.sql))
		}
		database = fmt.Sprintf("%.2f ms a read (pg_stat_statements, %d calls)", (msAfter-msBefore)/float64(calls), calls)
	}

	reading := forced.explain(t, statement, warmed+len(reads))
	t.Logf("EXPLAIN (ANALYZE, BUFFERS) of %s's statement under %s (plan_cache_mode = %s, jit = %s):\n%s", request.name, name, reading.mode, reading.jit, reading.plan)
	cpu, wall := priorityListQuantiles(reads, func(read priorityListRead) time.Duration { return read.cpu }),
		priorityListQuantiles(reads, func(read priorityListRead) time.Duration { return read.wall })
	t.Logf("%s: %d reads of %s on one connection after %d warm ones (plan_cache_mode = %s, jit = %s; the connection ran the statement under %d generic and %d custom plans): CPU p50 %s, p90 %s; wall p50 %s, p90 %s; database time %s",
		described, len(reads), target, warmed, reading.mode, reading.jit, reading.generic, reading.custom,
		cpu[0].Round(10*time.Microsecond), cpu[1].Round(10*time.Microsecond), wall[0].Round(10*time.Microsecond), wall[1].Round(10*time.Microsecond), database)
	if cpu[1] > priorityListBound {
		node, removed := reading.widestJoinFilter()
		t.Errorf("%s costs %s of CPU at the 90th percentile, over the bound of %s (%d of %d reads over it); its plan's widest join filter is %q, which threw away %.0f rows over its runs",
			described, cpu[1].Round(time.Millisecond), priorityListBound, over, len(reads), node.name(), removed)
	}
}

// priorityListRead is one read of a priority's list: the CPU time it cost this process and the
// database backend that ran its statement, and its wall time.
type priorityListRead struct {
	cpu, wall time.Duration
}

// priorityListQuantiles is the p50 and the p90 of what of reads gives.
func priorityListQuantiles(reads []priorityListRead, what func(priorityListRead) time.Duration) [2]time.Duration {
	sorted := make([]time.Duration, len(reads))
	for i, read := range reads {
		sorted[i] = what(read)
	}
	slices.Sort(sorted)
	return [2]time.Duration{nearestRank(sorted, 0.5), nearestRank(sorted, priorityListQuantile)}
}

// timedRead is one read of target (forcedPlan.read), with the CPU time it cost and its wall time.
// The CPU time is this process's (cputest.Process), every goroutine's, the server's handler and its
// pool among them, and that of the database backend of the forced plan's one connection, which runs
// the read's statement (backendCPU), each read just before and just after the read.
func (p forcedPlan) timedRead(t *testing.T, target string) priorityListRead {
	t.Helper()
	process, backend := cputest.Process(), p.backendCPU(t)
	began := time.Now()
	p.read(t, target)
	wall := time.Since(began)
	return priorityListRead{cpu: cputest.Process() - process + p.backendCPU(t) - backend, wall: wall}
}

// backendCPU is the CPU time the database backend of the forced plan's one connection has run, the
// first field of its /proc/self/schedstat, read by that backend itself (pg_read_file, a
// superuser's call), so the reading holds wherever the server runs, in a container with process
// ids of its own among them. A server that answers no such reading stops the CPU arm as
// cpuArmStops does, since a read's CPU time would then leave out its statement's.
func (p forcedPlan) backendCPU(t *testing.T) time.Duration {
	t.Helper()
	var schedstat string
	if err := p.store.Pool.QueryRow(context.Background(), "select pg_read_file('/proc/self/schedstat')").Scan(&schedstat); err != nil {
		testdb.SkipOutsideCI(t, "the CPU arm of the priority list's bound reads the database backend's CPU time from its /proc/self/schedstat through pg_read_file, which this server does not answer (%v): a server under gVisor shows no such file, and a role that is no superuser may not read it", err)
	}
	fields := strings.Fields(schedstat)
	if len(fields) == 0 {
		t.Fatalf("UNKNOWN: the database backend's /proc/self/schedstat reads %q, which holds no CPU time", schedstat)
	}
	nanoseconds, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		t.Fatalf("UNKNOWN: the database backend's /proc/self/schedstat reads %q, whose first field is no CPU time: %v", schedstat, err)
	}
	return time.Duration(nanoseconds)
}

// The buffer arm holds the part of R1's condition that is load on the database: the pages a read
// touches (shared buffers hit and read, from EXPLAIN (ANALYZE, BUFFERS)), which no machine's load
// changes. Each request is held to the shape of its sound plan under each forced plan mode
// (priorityListShapes): per table, how many full scans of its heap, which of its indexes it walks
// whole, how many range walks return the request's rows, and how many nodes probe it once a row.
// The bound of a table comes from that row, the table's pages and the request's rows alone, never
// from the plan run: a full scan may touch each page of the heap once, a whole-index walk each
// page of the index once, and a range walk or a probe node priorityListProbeBlocks blocks a row
// of the request (root, leaf and heap for the fixture's index heights). So a plan that reads a
// table more often than its row says fails naming the table, however its own loops count, and a
// table the shape has no row for has bound 0. What no scan of a table counts (the pages of TOAST
// a projection reads, among them) has bound 0 too.
const priorityListProbeBlocks = 3

// relationShape is the row of one table in a request's shape (priorityListShapes).
type relationShape struct {
	full   int
	walks  []string
	ranges int
	probes int
}

// priorityListShapes is the shape of each request's sound plan, by whether it is a page and by
// forced plan mode, read from those plans on the production-count corpus (the plans this test
// prints): the list and the open list share one shape, and so do a page on /api/v1 and /api/v2.
var priorityListShapes = map[bool]map[string]map[string]relationShape{
	false: {
		"force_custom_plan": {
			"issues":                        {full: 1},
			"priority_members":              {full: 2},
			"artifacts":                     {full: 1},
			"issue_resolved":                {full: 1},
			"priority_tuples":               {full: 1},
			"issue_links":                   {full: 1},
			"priority_nodes":                {full: 2},
			"projects":                      {full: 1},
			"delivery_rank_issue_revisions": {probes: 1},
		},
		"force_generic_plan": {
			"issues":                        {full: 1},
			"priority_members":              {full: 1, ranges: 1},
			"artifacts":                     {full: 1},
			"issue_resolved":                {full: 1},
			"priority_tuples":               {full: 1},
			"issue_links":                   {full: 1},
			"priority_nodes":                {full: 2},
			"projects":                      {full: 1},
			"delivery_rank_issue_revisions": {probes: 1},
		},
	},
	true: {
		"force_custom_plan": {
			"issues":                        {probes: 2},
			"priority_members":              {walks: []string{"priority_members_pkey"}, ranges: 1, probes: 1},
			"artifacts":                     {probes: 1},
			"issue_resolved":                {probes: 1},
			"priority_tuples":               {full: 1},
			"issue_links":                   {full: 1},
			"priority_nodes":                {full: 2, probes: 1},
			"projects":                      {probes: 1},
			"delivery_rank_issue_revisions": {probes: 1},
		},
		"force_generic_plan": {
			"issues":                        {probes: 2},
			"priority_members":              {walks: []string{"priority_members_order"}, ranges: 1, probes: 1},
			"artifacts":                     {probes: 1},
			"issue_resolved":                {probes: 1},
			"priority_tuples":               {full: 1},
			"issue_links":                   {full: 1},
			"priority_nodes":                {full: 3},
			"projects":                      {probes: 1},
			"delivery_rank_issue_revisions": {probes: 1},
		},
	},
}

// shape is the request's sound shape under the forced plan mode.
func (request priorityListRequest) shape(mode string) map[string]relationShape {
	return priorityListShapes[request.paged][mode]
}

// rows is how many rows the request answers: the list's issues, its open ones, or a page.
func (request priorityListRequest) rows() int {
	if request.paged {
		return priorityListPage
	}
	return request.answers
}

// bufferViolations is each table of reading's plan that touches more blocks than shape allows it
// for a request of rows rows, and what no scan of a table counts, each as one line naming it;
// none for a plan that keeps to the shape.
func (c listCorpus) bufferViolations(t *testing.T, reading forcedPlanReading, shape map[string]relationShape, rows int) []string {
	t.Helper()
	touched, scanned := map[string]float64{}, 0.0
	indexes := []string{}
	for _, node := range reading.top.everyNode() {
		if node.IndexName != "" && node.RelationName == "" {
			indexes = append(indexes, node.IndexName)
		}
	}
	tableOf := c.indexTables(t, indexes)
	for _, node := range reading.top.everyNode() {
		table := node.RelationName
		if table == "" && node.IndexName != "" {
			table = tableOf[node.IndexName]
		}
		if table == "" {
			continue
		}
		own := node.SharedHitBlocks + node.SharedReadBlocks
		for _, child := range node.Plans {
			own -= child.SharedHitBlocks + child.SharedReadBlocks
		}
		touched[table] += own
		scanned += own
	}
	// Every table the plan touched or the shape names, and every index the shape walks whole.
	named := map[string]bool{}
	for table := range touched {
		named[table] = true
	}
	for table := range shape {
		named[table] = true
	}
	tables := slices.Sorted(maps.Keys(named))
	for _, row := range shape {
		for _, index := range row.walks {
			named[index] = true
		}
	}
	pages := c.pagesOf(t, slices.Collect(maps.Keys(named)))
	over := []string{}
	for _, table := range tables {
		row := shape[table]
		bound := int64(row.full)*pages[table] + int64((row.ranges+row.probes)*priorityListProbeBlocks*rows)
		for _, index := range row.walks {
			bound += pages[index]
		}
		if touched[table] > float64(bound) {
			over = append(over, fmt.Sprintf("%s: %.0f blocks, over its bound of %d (%d full scans of its %d pages, whole walks of %v, %d range walks and %d probe nodes of %d rows at %d blocks each)",
				table, touched[table], bound, row.full, pages[table], row.walks, row.ranges, row.probes, rows, priorityListProbeBlocks))
		}
	}
	if outside := reading.buffers() - scanned; outside > 0 {
		over = append(over, fmt.Sprintf("outside every scan of a table: %.0f blocks, over its bound of 0 (pages no scan node counts, TOAST a projection reads among them)", outside))
	}
	return over
}

// pagesOf is the pages each named table or index holds now (its main fork's size over the block
// size), the pages a full scan or a whole walk of it touches once each.
func (c listCorpus) pagesOf(t *testing.T, names []string) map[string]int64 {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(),
		"select relname, pg_relation_size(oid) / current_setting('block_size')::bigint from pg_class where relname = any($1) and relkind in ('r', 'i')", names)
	if err != nil {
		t.Fatalf("read the pages of %v: %v", names, err)
	}
	defer rows.Close()
	pages := map[string]int64{}
	for rows.Next() {
		var name string
		var held int64
		if err := rows.Scan(&name, &held); err != nil {
			t.Fatalf("read the pages of %v: %v", names, err)
		}
		pages[name] = held
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pages of %v: %v", names, err)
	}
	return pages
}

// indexTables is the table each named index is on.
func (c listCorpus) indexTables(t *testing.T, indexes []string) map[string]string {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(),
		"select i.relname, r.relname from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class r on r.oid = x.indrelid where i.relname = any($1)", indexes)
	if err != nil {
		t.Fatalf("read the tables of %v: %v", indexes, err)
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var index, table string
		if err := rows.Scan(&index, &table); err != nil {
			t.Fatalf("read the tables of %v: %v", indexes, err)
		}
		tables[index] = table
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables of %v: %v", indexes, err)
	}
	return tables
}

// The buffer arm's planted defects, run on the forced plan's connection as the requests' own
// statements wrapped: a second pass over the issues heap under the list, a read of every issue's
// search vector (out of line, in TOAST, for most issues) under the list, and a read of every
// issue under a page of 50. Each must fail the arm by the table it reads beyond its shape, or, for
// TOAST, by what no scan of a table counts.
func TestTheListsBufferBoundFailsEachPlantedRead(t *testing.T) {
	// Not parallel, for the reason the bound's own test is not.
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	for _, plant := range []struct {
		name    string
		request priorityListRequest
		extra   string
		names   string
	}{
		{"a second pass over the issues heap", priorityListRequests[0], "select sum(length(title)) as read from issues", "issues: "},
		{"a read of every issue's TOAST", priorityListRequests[0], "select sum(length(search)) as read from issues", "outside every scan of a table: "},
		{"a page that reads every issue", priorityListRequests[2], "select sum(length(title)) as read from issues", "issues: "},
	} {
		t.Run(plant.name, func(t *testing.T) {
			target := plant.request.target(corpus)
			answer, statement := listingRequest(t, forced.handler, forced.trace, target)
			plant.request.listed(t, target, answer)
			planted := speedStatement{
				// The planted read's column is selected, so the planner cannot drop the read as unused.
				sql:       "select listed.*, planted.read from (" + statement.sql + ") listed cross join (" + plant.extra + ") planted",
				arguments: statement.arguments,
			}
			reading := forced.explainPlanted(t, planted)
			over := corpus.bufferViolations(t, reading, plant.request.shape(forced.mode), plant.request.rows())
			if !slices.ContainsFunc(over, func(line string) bool { return strings.HasPrefix(line, plant.names) }) {
				t.Errorf("the planted read %q is not caught by the buffer arm by %q: its violations are %q; the plan:\n%s",
					plant.name, strings.TrimSuffix(plant.names, ": "), over, reading.plan)
			}
			t.Logf("%s is caught: %s", plant.name, strings.Join(over, "; "))
		})
	}
}

// explainPlanted reads statement's plan on the forced plan's connection, as explain does, for a
// statement no request sends, so with no count of the runs the connection made of it.
func (p forcedPlan) explainPlanted(t *testing.T, statement speedStatement) forcedPlanReading {
	t.Helper()
	ctx := context.Background()
	connection, err := p.store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the forced plan's connection: %v", err)
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, "prepare planted_statement as "+statement.sql); err != nil {
		t.Fatalf("prepare the planted read: %v", err)
	}
	defer func() {
		if _, err := connection.Exec(ctx, "deallocate planted_statement"); err != nil {
			t.Errorf("deallocate the planted read: %v", err)
		}
	}()
	var raw []byte
	if err := connection.QueryRow(ctx, "explain (analyze, buffers, format json) execute planted_statement"+speedLiterals(t, statement.arguments)).Scan(&raw); err != nil {
		t.Fatalf("explain the planted read: %v", err)
	}
	var plans []struct {
		Plan analyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the planted read's plan: %d plans, %v", len(plans), err)
	}
	return forcedPlanReading{top: plans[0].Plan, plan: string(raw), mode: p.mode}
}

// The lock arm holds the part of R1's condition a read's CPU time cannot see, a read that waits:
// while a transaction holds what an ordinary writer of the list's tables holds, ROW EXCLUSIVE on
// each table the request's plan reads and the row lock an update of one listed issue takes (FOR NO
// KEY UPDATE), each request still answers. The test waits for the answer with no span of its own;
// what fails it is the reading backend waiting on a lock (pg_blocking_pids), which it names. The
// planted row is a read that takes a conflicting lock: the list's statement run in a transaction
// that first takes SHARE on issues. The arm must name that lock.
func TestAPriorityListAnswersWhileAWriterHoldsItsTables(t *testing.T) {
	// Not parallel, for the reason the bound's own test is not.
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	for _, request := range priorityListRequests {
		t.Run(request.name, func(t *testing.T) {
			target := request.target(corpus)
			answer, statement := listingRequest(t, forced.handler, forced.trace, target)
			listed := request.listed(t, target, answer)
			warmed := forced.warm(t, target, time.Now(), time.Hour)
			tables := corpus.planTables(t, forced.explain(t, statement, warmed))
			for _, read := range []struct {
				name    string
				planted bool
			}{
				{"the server's read", false},
				{"a read that first takes SHARE on issues", true},
			} {
				t.Run(read.name, func(t *testing.T) {
					run := func() error {
						response := httptest.NewRecorder()
						forced.handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, target, nil, "alice"))
						if response.Code != http.StatusOK {
							return fmt.Errorf("read %s: status %d: %.300s", target, response.Code, response.Body.String())
						}
						return nil
					}
					if read.planted {
						run = forced.readTakingShare(statement)
					}
					blocked := corpus.readWhileAWriterHolds(t, forced, tables, listed[0].Key, run)
					switch {
					case read.planted && !strings.Contains(blocked, "ShareLock on issues"):
						t.Errorf("the planted read waits on %q, want the lock arm to name its ShareLock on issues", blocked)
					case !read.planted && blocked != "":
						t.Errorf("%s waits while a writer holds the tables its plan reads (%v): it waits on %s", request.name, tables, blocked)
					}
				})
			}
		})
	}
}

// planTables is every table reading's plan reads, each once, an index's by its table.
func (c listCorpus) planTables(t *testing.T, reading forcedPlanReading) []string {
	t.Helper()
	indexes := []string{}
	for _, node := range reading.top.everyNode() {
		if node.IndexName != "" && node.RelationName == "" {
			indexes = append(indexes, node.IndexName)
		}
	}
	tableOf := c.indexTables(t, indexes)
	tables := []string{}
	for _, node := range reading.top.everyNode() {
		table := node.RelationName
		if table == "" {
			table = tableOf[node.IndexName]
		}
		if table != "" && !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	slices.Sort(tables)
	return tables
}

// readTakingShare is the planted read of the lock arm: statement, run on the forced plan's one
// connection in a transaction that first takes SHARE on issues, which an ordinary writer's ROW
// EXCLUSIVE conflicts with.
func (p forcedPlan) readTakingShare(statement speedStatement) func() error {
	return func() error {
		ctx := context.Background()
		connection, err := p.store.Pool.Acquire(ctx)
		if err != nil {
			return fmt.Errorf("take the forced plan's connection: %w", err)
		}
		defer connection.Release()
		tx, err := connection.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin the planted read: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, "lock table issues in share mode"); err != nil {
			return fmt.Errorf("take SHARE on issues: %w", err)
		}
		rows, err := tx.Query(ctx, statement.sql, statement.arguments...)
		if err != nil {
			return fmt.Errorf("run the planted read: %w", err)
		}
		rows.Close()
		return rows.Err()
	}
}

// readWhileAWriterHolds runs read while a transaction of its own holds ROW EXCLUSIVE on each of
// tables and FOR NO KEY UPDATE on the issue whose key is key, and answers what read's backend, the
// forced plan's one connection, waited on, or "" where read answered without waiting. It waits for
// one of the two with no span of its own (testwait.Until). Once the backend is seen waiting, the
// writer ends, so read ends too, and its error is reported where it had one.
func (c listCorpus) readWhileAWriterHolds(t *testing.T, forced forcedPlan, tables []string, key string, read func() error) string {
	t.Helper()
	ctx := context.Background()
	var reader int32
	if err := forced.store.Pool.QueryRow(ctx, "select pg_backend_pid()").Scan(&reader); err != nil {
		t.Fatalf("read the forced plan's backend: %v", err)
	}
	writer, err := c.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	ended := false
	end := func() {
		if !ended {
			ended = true
			if err := writer.Rollback(ctx); err != nil {
				t.Errorf("end the writer: %v", err)
			}
		}
	}
	defer end()
	for _, table := range tables {
		if _, err := writer.Exec(ctx, "lock table "+pgIdentifier(table)+" in row exclusive mode"); err != nil {
			t.Fatalf("take ROW EXCLUSIVE on %s: %v", table, err)
		}
	}
	var held int
	if err := writer.QueryRow(ctx, "select 1 from issues where key = $1 for no key update", key).Scan(&held); err != nil {
		t.Fatalf("take the row lock of issue %s: %v", key, err)
	}

	done := make(chan error, 1)
	go func() { done <- read() }()
	var answered error
	blocked := testwait.Until(t, "the read's answer, or its backend waiting on a lock", func() (string, bool) {
		select {
		case answered = <-done:
			return "", true
		default:
		}
		var waitedOn string
		err := c.database.Pool.QueryRow(ctx, `select coalesce(string_agg(l.mode || ' on ' || coalesce(l.relation::regclass::text, l.locktype), ', '), '')
			from pg_locks l where l.pid = $1 and not l.granted and cardinality(pg_blocking_pids($1)) > 0`, reader).Scan(&waitedOn)
		if err != nil {
			t.Errorf("read what backend %d waits on: %v", reader, err)
			return "", false
		}
		return waitedOn, waitedOn != ""
	})
	if blocked != "" {
		end()
		answered = testwait.Until(t, "the read's end once the writer ended", func() (error, bool) {
			select {
			case err := <-done:
				return err, true
			default:
				return nil, false
			}
		})
	}
	if answered != nil {
		t.Errorf("the read while a writer held its tables failed: %v", answered)
	}
	return blocked
}

// pgIdentifier quotes name as a Postgres identifier.
func pgIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
