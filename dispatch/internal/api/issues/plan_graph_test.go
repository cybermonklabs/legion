package issues

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

// The role of a task that attests other work decides which work its merge holds, so a change of
// that role changes the plan's graph although the task stays a check.
func TestAProducerRoleOfACheckChangesThePlanGraph(t *testing.T) {
	t.Parallel()
	plan := func(role string) *workflowstore.Plan {
		return &workflowstore.Plan{ID: "plan", Tasks: []workflowstore.PlanTask{
			{ID: "work", Role: "implementer"},
			{ID: "check", Role: role, Merges: new(true), Attests: []string{"work"}},
		}}
	}
	if !changesTaskPlanGraph(plan("reviewer"), "plan", plan("implementer").Tasks) {
		t.Error("a check that became an implementer's left the plan's graph unchanged")
	}
	if changesTaskPlanGraph(plan("reviewer"), "plan", plan("reviewer").Tasks) {
		t.Error("the same plan changed its own graph")
	}
}
