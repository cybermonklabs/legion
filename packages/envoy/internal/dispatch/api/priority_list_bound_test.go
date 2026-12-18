//go:build !race

package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What a priority's issue list is held to, from R1 of dispatch://INFRA-5609: 9 of 10 reads within
// 200 ms, read 200 times on one connection after ten reads that warm it. Each read is held to the
// CPU time the server and its database spend on it (priorityListRead), which the race detector
// stretches, so this file is out of the race build, and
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
// Each read is held to the CPU time it costs, as the server answers it, sign-in and encoding
// included, on a server whose pool holds one connection: the CPU time of this process, which serves
// it, and that of the database backend of that connection, which runs its statement
// (forcedPlan.backendCPU). A read's wall time also counts every moment a loaded machine leaves
// either process off a core, which no plan or code of the read decides; its CPU time leaves that
// out, and still holds the plan R1 was written against, whose loop over every issue costs the
// backend seconds of CPU. The connection is held to having run every read under the plan named
// (forcedPlan.explain). The test prints each request's p50 and p90 on each plan, of CPU and of wall
// time, the database's time for each read where the server preloads pg_stat_statements, and the
// plan itself, run under EXPLAIN (ANALYZE, BUFFERS).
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
					measurePriorityList(t, corpus, forced, request, plan.name)
				})
			}
		})
	}
}

// The control of the bound above: a plan that reads the same rows the slow way costs more CPU than
// the bound allows, so the reading can fail, and what it fails on is the plan rather than the
// machine. The planner of the forced plan's one connection is left no index to use
// (enable_indexscan, enable_bitmapscan, enable_indexonlyscan off, the planner settings a session
// may set), which is how R1's own fault read before the indexes it asks for: the list's rows are
// found by a sequential scan of every issue and sorted. The same reads, measured the same way, must
// be over the bound at the 90th percentile.
func TestTheListsBoundFailsAPlanThatScansEveryIssue(t *testing.T) {
	// Not parallel, for the reason the bound's own test is not.
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	connection, err := forced.store.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the forced plan's one connection: %v", err)
	}
	for _, setting := range []string{"enable_indexscan", "enable_bitmapscan", "enable_indexonlyscan"} {
		if _, err := connection.Exec(context.Background(), "set "+setting+" = off"); err != nil {
			connection.Release()
			t.Fatalf("set %s off on the forced plan's connection: %v", setting, err)
		}
	}
	connection.Release()

	target := "/api/v1/issues?advances=" + corpus.priorities[0]
	forced.read(t, target)
	// Ten reads, the warm reads of the bound's own measurement, then as many more as it takes for
	// the 90th percentile to pass the bound; a plan this slow passes it in the first ten.
	reads := make([]priorityListRead, 0, priorityListReads)
	for range warmReads {
		reads = append(reads, forced.timedRead(t, target))
	}
	for len(reads) < priorityListReads &&
		priorityListQuantiles(reads, func(read priorityListRead) time.Duration { return read.cpu })[1] <= priorityListBound {
		reads = append(reads, forced.timedRead(t, target))
	}
	cpu := priorityListQuantiles(reads, func(read priorityListRead) time.Duration { return read.cpu })
	t.Logf("with no index to use, %d reads of %s cost CPU p50 %s, p90 %s", len(reads), target,
		cpu[0].Round(10*time.Microsecond), cpu[1].Round(10*time.Microsecond))
	if cpu[1] <= priorityListBound {
		t.Errorf("a plan that scans every issue costs %s of CPU at the 90th percentile, within the bound of %s: the bound's reading cannot fail, so it says nothing about the plan",
			cpu[1].Round(time.Millisecond), priorityListBound)
	}
}

// measurePriorityList reads one request of the largest priority's list on the forced plan and
// holds it to the bound.
func measurePriorityList(t *testing.T, corpus listCorpus, forced forcedPlan, request priorityListRequest, name string) {
	t.Helper()
	target := "/api/v1/issues?advances=" + corpus.priorities[0] + request.query
	if request.v2 {
		target = "/api/v2/issues?advances=" + corpus.priorities[0] + request.query
	}
	described := request.name + " under " + name

	// What the read answers, before any read is timed: a timing of a wrong answer is worth nothing.
	answer, statement := listingRequest(t, forced.handler, forced.trace, target)
	switch {
	case request.v2:
		listed := decodeBody[page[model.IssueSummary]](t, answer)
		if len(listed.Items) != priorityListPage || listed.Total != request.answers {
			t.Fatalf("%s answers %d issues of %d, want %d of %d", target, len(listed.Items), listed.Total, priorityListPage, request.answers)
		}
	case request.paged:
		page := decodeBody[model.IssueSummaryPage](t, answer)
		if len(page.Issues) != priorityListPage || page.Total != request.answers {
			t.Fatalf("%s answers %d issues of %d, want %d of %d", target, len(page.Issues), page.Total, priorityListPage, request.answers)
		}
	default:
		if issues := decodeBody[[]model.IssueSummary](t, answer); len(issues) != request.answers {
			t.Fatalf("%s answers %d issues, want %d", target, len(issues), request.answers)
		}
	}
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
// first field of its /proc/self/schedstat, read by that backend itself (pg_read_file), so the
// reading holds wherever the server runs, in a container with process ids of its own among them. A
// server that answers no such reading stops the test as UNKNOWN, since a read's CPU time would
// then leave out its statement's.
func (p forcedPlan) backendCPU(t *testing.T) time.Duration {
	t.Helper()
	var schedstat string
	if err := p.store.Pool.QueryRow(context.Background(), "select pg_read_file('/proc/self/schedstat')").Scan(&schedstat); err != nil {
		t.Fatalf("UNKNOWN: the database backend's CPU time cannot be read from /proc/self/schedstat, so a read's CPU time would leave out its statement's: %v", err)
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
