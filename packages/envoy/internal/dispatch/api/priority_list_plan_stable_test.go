package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	planStableRatio      = 2.0
	planStableWarmBudget = time.Minute
)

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

func readPlanStable(t *testing.T, database *store.Store, target, mode string) forcedPlanReading {
	t.Helper()
	forced := newForcedPlan(t, database, mode)
	began := time.Now()
	_, statement := listingRequest(t, forced.handler, forced.trace, target)
	return forced.explain(t, statement, forced.warm(t, target, began, planStableWarmBudget))
}
