package api

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
)

// register_plan takes a plan in which two tasks merge: the separate-task-merges entry
// (contract_20261224174911_separate-task-merges.go) says "register_plan takes independent merging
// tasks. Each task's merge wait belongs to that task". The refusal this route gave before that
// entry, "the plan has 2 tasks that merge (a, b), and this release merges one task of an issue",
// is in no file of plan/validate.go here. The route reads the task plan Dispatch holds, so the
// stand-in is the one that serves it (dispatch.TaskPlanClient).
func TestThePlanRouteTakesAPlanInWhichTwoTasksMerge(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	h, facts, client := taskRegistrationHarness(t)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	first := dispatch.DocumentBlock{ID: "a", BlockID: issue + "/plan-md#a@1", Type: plan.TaskBlockType,
		Attributes: map[string]string{"role": "implementer", "merges": "true"}, Text: "Build the widget."}
	second := dispatch.DocumentBlock{ID: "b", BlockID: issue + "/plan-md#b@1", Type: plan.TaskBlockType,
		Attributes: map[string]string{"role": "implementer", "merges": "true",
			"needs": "dispatch://" + issue + "/artifact/plan-md#b-a"}, Text: "Build the other widget."}
	client.givePlan(planDoc, 1, first, second)

	answer := registerPlan(h, grant, issue, planDoc, 1)
	if answer.Code != http.StatusOK {
		t.Fatalf("register_plan of a plan whose tasks a and b both merge = %d %s, want 200: each task's merge is its own", answer.Code, answer.Body)
	}
	selected := client.snapshot.Plan
	want := []dispatch.WorkflowTask{
		{ID: "a", BlockID: issue + "/plan-md#a@1", Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(true)},
		{ID: "b", BlockID: issue + "/plan-md#b@1", Role: "implementer", Type: "implementation", Needs: []string{"a"}, Merges: new(true)},
	}
	if client.writes != 1 || selected == nil || !reflect.DeepEqual(selected.Tasks, want) {
		t.Fatalf("Dispatch selected %+v after %d writes, want both merging tasks %+v", selected, client.writes, want)
	}
	assertNoPositionalRegistration(t, h, facts, issue)
}
