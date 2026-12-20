package api

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// What R3 of dispatch://INFRA-5609 holds a listing request to: no more than twice the shared
// buffers on the generic plan than on the plan made for its arguments. planStableWarmBudget bounds
// the warm reads (forcedPlan.warm): a read that takes longer than this is already the fault.
const (
	planStableRatio      = 2.0
	planStableWarmBudget = time.Minute
)

// TestNoListingRequestReadsMoreOnTheGenericPlan holds the listing requests a page sends, beside
// the two TestAPriorityListAnswersWithinItsBoundOnEveryPlan times, to R3: on the generic plan,
// whose one-issue estimate made the listing's joins loop (issueListFilters), a request reads at
// most twice the shared buffers it reads on the plan made for its arguments. Buffers are what the
// plan reads, not how fast the machine reads them, so the bound holds on any box and under the
// race detector. A plain /api/v2 read never runs its generic plan: its transaction plans every
// statement for its values whatever the connection's plan_cache_mode (inPlainReadSnapshot), so its
// requests are held to that instead.
//
// Two of the requests are on the seed of cmd/dispatch-seed --scale 1 (ten projects, the largest of
// 8,000 issues) that the database DISPATCH_BENCH_DATABASE_URL names holds: the seed takes about an
// hour to write, so the test reads one a build Job wrote rather than writing its own, as
// TestStatementTimings does. CI leaves the variable unset, so there the test reads the last
// requests alone and says so in its first line; c-plan-stable's run refuses to start without the
// variable. The two are the largest project's list as the project list sends it
// (`?project=<p>&open=true`), and the same list with moves and no `open`, an API caller's shape
// that reads the components of every issue of the project. The last are on the corpus of
// production's counts (seedListCorpus): the priorities page's parked list as the page sends it
// (`?advances=any&own=true&status=backlog&status=icebox&moved=true`, the page's BACKLOG, which
// reads the stored text's advances_originating arm) and as advancesIssuesParams builds it for an
// API caller (no `own`, with `open`), the second also as GET /api/v2/issues answers it, the
// largest priority's pinned issues of two projects updated before a bound, which only /api/v2 can
// ask (a project named twice, updated_to), and two pages of 250 of priority 0 on /api/v2, across
// projects and in one project. Each /api/v2 request is read by its page's keys read, the plain
// /api/v2 keys text a request with no route_status sends (issuePlainListingV2Query), which no
// /api/v1 request sends, and which carries the count of every issue its filters keep where the page
// counts beside its keys; the pinned request, which counts apart, is read also by that count, which
// it sends after its keys in its transaction (plainV2CountTexts).
// The test writes nothing to the seeded database but what a test server writes when it starts: its
// two people.
//
// Each /api/v1 request goes through a server whose pool holds one connection under the plan named
// (newForcedPlan), warmed (forcedPlan.warm, within planStableWarmBudget), and then the statement it
// sent, with the arguments it sent, runs under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE) on that
// connection. The test prints each request's shared buffers (the plan's) and time on both plans
// and their ratio, and on a ratio above 2 the three nodes of the generic plan that ran the most
// times. Each /api/v2 request goes through a server whose one connection forces the generic plan,
// and its statement must have run every time under a plan made for its values
// (requirePlannedForItsValues).
func TestNoListingRequestReadsMoreOnTheGenericPlan(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	type planStableRequest struct {
		name     string
		database *store.Store
		target   string
		texts    []string
		v2       bool
	}
	requests := []planStableRequest{}
	seed := "not read: " + benchtime.DatabaseURLEnv + " is unset, as CI leaves it, so the two --scale 1 requests are not read"
	if benchURL := os.Getenv(benchtime.DatabaseURLEnv); benchURL != "" {
		bench, err := store.Open(context.Background(), benchURL)
		if err != nil {
			t.Fatalf("open %s: %v", benchtime.DatabaseURLEnv, err)
		}
		testcleanup.Add(t, bench.Pool.Close)
		var project string
		var issues, open int
		if err := bench.Pool.QueryRow(context.Background(), `
			select project_key, count(*), count(*) filter (where closed_at is null)
			from issues group by project_key order by count(*) desc, project_key limit 1`).Scan(&project, &issues, &open); err != nil {
			t.Fatalf("read the seed's largest project: %v", err)
		}
		seed = fmt.Sprintf("the largest project of %s, %s, holds %d issues, %d open", benchtime.DatabaseURLEnv, project, issues, open)
		requests = append(requests,
			planStableRequest{"the largest project's list", bench, "/api/v1/issues?project=" + project + "&open=true", listingStatements, false},
			planStableRequest{"the largest project's list with moves", bench, "/api/v1/issues?project=" + project + "&moved=true", listingStatements, false})
	}
	t.Logf("%s; seed: %s", corpus.String(), seed)
	requests = append(requests, planStableRequest{"the priorities page's parked list as the page sends it", corpus.database,
		"/api/v1/issues?advances=any&own=true&status=backlog&status=icebox&moved=true", listingStatements, false},
		planStableRequest{"the priorities page's parked list", corpus.database,
			"/api/v1/issues?advances=any&status=backlog&status=icebox&moved=true&open=true", listingStatements, false})
	for _, v2 := range []struct {
		name, target string
		countsApart  bool
	}{
		{"the priorities page's parked list on /api/v2", "/api/v2/issues?advances=any&status=backlog&status=icebox&moved=true&open=true", false},
		{"a priority's pinned issues of two projects on /api/v2",
			"/api/v2/issues?advances=" + corpus.priorities[0] + "&pinned=true&project=PRD01&project=PRD02&updated_to=2100-01-01T00:00:00Z", true},
		{"a page of priority 0 on /api/v2", "/api/v2/issues?priority=0&limit=250", false},
		{"a page of priority 0 of one project on /api/v2", "/api/v2/projects/PRD01/issues?priority=0&limit=250", false},
	} {
		requests = append(requests, planStableRequest{v2.name, corpus.database, v2.target, listingStatements, true})
		if v2.countsApart {
			requests = append(requests, planStableRequest{"the count of " + v2.name, corpus.database, v2.target, plainV2CountTexts(), true})
		}
	}

	for _, request := range requests {
		t.Run(request.name, func(t *testing.T) {
			if request.v2 {
				requirePlannedForItsValues(t, request.database, request.target, request.texts)
				return
			}
			custom := readPlanStable(t, request.database, request.target, request.texts, "force_custom_plan")
			generic := readPlanStable(t, request.database, request.target, request.texts, "force_generic_plan")
			ratio := generic.buffers() / custom.buffers()
			t.Logf("%s (%s): %.0f shared buffers in %.1f ms on the generic plan, %.0f in %.1f ms on the plan made for its arguments: %.2fx, at most %.2fx (jit = %s)",
				request.name, request.target, generic.buffers(), generic.milliseconds, custom.buffers(), custom.milliseconds, ratio, planStableRatio, generic.jit)
			if ratio > planStableRatio {
				t.Errorf("%s reads %.0f shared buffers on the generic plan against %.0f on the plan made for its arguments, %.2fx, above %.2fx; the generic plan's most-run nodes are %s",
					request.target, generic.buffers(), custom.buffers(), ratio, planStableRatio, generic.busiest(3))
			}
		})
	}
}

// requirePlannedForItsValues sends target through a server whose one connection forces the
// generic plan, warms it, and holds the one statement of texts the read sent to having run every
// time under a plan made for its values, as a plain /api/v2 read's transaction plans it.
func requirePlannedForItsValues(t *testing.T, database *store.Store, target string, texts []string) {
	t.Helper()
	forced := newForcedPlan(t, database, "force_generic_plan")
	began := time.Now()
	_, statement := requestStatement(t, forced.handler, forced.trace, target, texts)
	runs := forced.warm(t, target, began, planStableWarmBudget)
	generic, custom := plannedRuns(t, forced.store.Pool, statement)
	t.Logf("%s on a connection that forces the generic plan: %d runs under plans made for their values, %d under the generic plan", target, custom, generic)
	if generic != 0 || custom < int64(runs) {
		t.Errorf("%s ran %d times under the generic plan and %d under plans made for their values on a connection that forces the generic plan, want all of its %d runs planned for their values",
			target, generic, custom, runs)
	}
}

// readPlanStable sends target through a forced plan of mode over database, warms it, and reads the
// one statement of texts the first read sent, with its arguments, on its connection.
func readPlanStable(t *testing.T, database *store.Store, target string, texts []string, mode string) forcedPlanReading {
	t.Helper()
	forced := newForcedPlan(t, database, mode)
	began := time.Now()
	_, statement := requestStatement(t, forced.handler, forced.trace, target, texts)
	return forced.explain(t, statement, forced.warm(t, target, began, planStableWarmBudget))
}
