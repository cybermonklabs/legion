package api

import (
	"context"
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
		texts    []string
		v2       bool
	}
	requests := []planStableRequest{}
	t.Log(corpus.String())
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

func requirePlannedForItsValues(t *testing.T, database *store.Store, target string, texts []string) {
	t.Helper()
	forced := newForcedPlan(t, database, "force_generic_plan")
	began := time.Now()
	_, statement := requestStatement(t, forced.handler, forced.trace, target, texts)
	runs := forced.warm(t, target, began, planStableWarmBudget)
	tx, err := beginAsRequest(forced.server)
	if err != nil {
		t.Fatalf("begin on the one connection the forced plan's requests run on: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	generic, custom := plannedRuns(t, tx, statement)
	t.Logf("%s on a connection that forces the generic plan: %d runs under plans made for their values, %d under the generic plan", target, custom, generic)
	if generic != 0 || custom < int64(runs) {
		t.Errorf("%s ran %d times under the generic plan and %d under plans made for their values on a connection that forces the generic plan, want all of its %d runs planned for their values",
			target, generic, custom, runs)
	}
}

func readPlanStable(t *testing.T, database *store.Store, target string, texts []string, mode string) forcedPlanReading {
	t.Helper()
	forced := newForcedPlan(t, database, mode)
	began := time.Now()
	_, statement := requestStatement(t, forced.handler, forced.trace, target, texts)
	return forced.explain(t, statement, forced.warm(t, target, began, planStableWarmBudget))
}
