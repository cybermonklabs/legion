package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestThePlanRouteRefusesAPlanInWhichTwoTasksMerge(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	merging := taskBlock("a", "implementer reviewer")
	merging.Attributes["merges"] = "true"
	last := taskBlock("b", "implementer reviewer")
	last.Attributes["merges"] = "true"
	statuses.givePlan(planDoc, 1, merging, needing(last, "a"))

	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1),
		PlanReason{Reason: "the plan has 2 tasks that merge (a, b), and this release merges one task of an issue. This release of Legion does not carry it out yet."})
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the refused plan recorded %#v, want nothing", got)
	}
}
