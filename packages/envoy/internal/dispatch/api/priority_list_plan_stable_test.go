package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What R3 of dispatch://INFRA-5609 holds a listing request to: no more than twice the shared
// buffers on the generic plan than on the plan made for its arguments. planStableWarmBudget bounds
// the warm reads (forcedPlan.warm): a read that takes longer than this is already the fault.
const (
	planStableRatio      = 2.0
	planStableWarmBudget = time.Minute
)

// TestNoListingRequestReadsMoreOnTheGenericPlan holds the listing requests a page sends, beside
// the ones TestAPriorityListAnswersWithinItsBoundOnEveryPlan reads, to R3: on the generic plan,
// whose one-issue estimate made the listing's joins loop (issueListFilters), a request reads at
// most twice the shared buffers it reads on the plan made for its arguments. Buffers are what the
// plan reads, not how fast the machine reads them, so the bound holds on any box and under the
// race detector.
//
// The requests are on the corpus of
// production's counts (seedListCorpus): the priorities page's parked list as the page sends it
// (`?advances=any&own=true&status=backlog&status=icebox&moved=true`, the page's BACKLOG, which
// reads the stored text's advances_originating arm) and as advancesIssuesParams builds it for an
// API caller (no `own`, with `open`), the second also as GET /api/v2/issues answers it, and the
// largest priority's pinned issues of two projects updated before a bound, which only /api/v2 can
// ask (a project named twice, updated_to). The /api/v2 two run the texts of GET /api/v2/issues a
// request with no route_status sends (listingTextsV2.walk.paged and .pinnedPaged), which
// no /api/v1 request sends. The test writes nothing to the seeded database but what a test server
// writes when it starts: its two people.
//
// Each request goes through a server whose pool holds one connection under the plan named
// (newForcedPlan), warmed (forcedPlan.warm, within planStableWarmBudget), and then the statement it
// sent, with the arguments it sent, runs under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE) on that
// connection. The test prints each request's shared buffers (the plan's) and time on both plans
// and their ratio, and on a ratio above 2 the three nodes of the generic plan that ran the most
// times.
// If this test fails because it is brittle, delete it.
func TestNoListingRequestReadsMoreOnTheGenericPlan(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	type planStableRequest struct {
		name     string
		database *store.Store
		target   string
	}
	requests := []planStableRequest{}
	t.Log(corpus.String())
	requests = append(requests, planStableRequest{"the priorities page's parked list as the page sends it", corpus.database,
		"/api/v1/issues?advances=any&own=true&status=backlog&status=icebox&moved=true"},
		planStableRequest{"the priorities page's parked list", corpus.database,
			"/api/v1/issues?advances=any&status=backlog&status=icebox&moved=true&open=true"},
		planStableRequest{"the priorities page's parked list on /api/v2", corpus.database,
			"/api/v2/issues?advances=any&status=backlog&status=icebox&moved=true&open=true"},
		planStableRequest{"a priority's pinned issues of two projects on /api/v2", corpus.database,
			"/api/v2/issues?advances=" + corpus.priorities[0] + "&pinned=true&project=PRD01&project=PRD02&updated_to=2100-01-01T00:00:00Z"})

	for _, request := range requests {
		t.Run(request.name, func(t *testing.T) {
			custom := readPlanStable(t, request.database, request.target, "force_custom_plan")
			generic := readPlanStable(t, request.database, request.target, "force_generic_plan")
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

// readPlanStable sends target through a forced plan of mode over database, warms it, and reads the
// listing statement the first read sent, with its arguments, on its connection.
func readPlanStable(t *testing.T, database *store.Store, target, mode string) forcedPlanReading {
	t.Helper()
	forced := newForcedPlan(t, database, mode)
	began := time.Now()
	_, statement := listingRequest(t, forced.handler, forced.trace, target)
	return forced.explain(t, statement, forced.warm(t, target, began, planStableWarmBudget))
}
