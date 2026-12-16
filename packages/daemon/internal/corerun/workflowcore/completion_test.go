package workflowcore_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// The intake result of each answer the runner gives a completion: what the completion route
// answers and whether the fact's key stays marked, which the route reads as it reads the result of
// any handler.
func TestTheCompletionsResultIsTheRunnersAnswer(t *testing.T) {
	t.Parallel()
	fact := intake.HandoffComplete{Issue: issueKey, Role: claim.RoleTester, Claim: "tok-tester", Task: "a", Generation: 7, Serving: 7}
	owe := func(task, role string) workflow.Effect {
		return workflow.Effect{ID: 1, Kind: workflow.EffectOweTask, Owe: workflow.Owe{Claim: "tok-" + role, Role: role, Task: task}}
	}
	refuse := workflow.Effect{ID: 2, Kind: workflow.EffectRefuse, Refuse: workflow.Refusal{Status: 409, Code: "HANDOFF_STALE_ENTRY", Words: "behind"}}
	recorded := &intake.Refusal{Status: 409, Code: workflowcore.AlreadyRecordedCode, Message: "this completion was already received; this call changed nothing"}
	for _, c := range []struct {
		name   string
		result corerun.Result[workflow.Effect]
		want   intake.Result
	}{
		{"a taken completion names the role whose task on its task it owes",
			corerun.Result[workflow.Effect]{Effects: []workflow.Effect{owe("b", "implementer"), owe("a", "reviewer")}, Spent: true},
			intake.Result{Started: []claim.Role{claim.RoleReviewer}}},
		{"a taken completion that owes two tasks on its task names both roles in order",
			corerun.Result[workflow.Effect]{Effects: []workflow.Effect{owe("a", "tester"), owe("b", "implementer"), owe("a", "reviewer")}, Spent: true},
			intake.Result{Started: []claim.Role{claim.RoleTester, claim.RoleReviewer}}},
		{"a taken completion that owes no task on its task names no started role",
			corerun.Result[workflow.Effect]{Effects: []workflow.Effect{owe("b", "implementer")}, Spent: true},
			intake.Result{}},
		{"a refusal the core left unspent leaves the key unmarked",
			corerun.Result[workflow.Effect]{Effects: []workflow.Effect{owe("a", "tester"), refuse}},
			intake.Result{Refusal: &intake.Refusal{Status: 409, Code: "HANDOFF_STALE_ENTRY", Message: "behind"}, Unspent: true}},
		{"a refusal the core spent keeps the key marked",
			corerun.Result[workflow.Effect]{Effects: []workflow.Effect{refuse}, Spent: true},
			intake.Result{Refusal: &intake.Refusal{Status: 409, Code: "HANDOFF_STALE_ENTRY", Message: "behind"}}},
		{"a key spent before is already recorded and keeps the key marked",
			corerun.Result[workflow.Effect]{Effects: []workflow.Effect{owe("a", "reviewer")}, Repeat: true},
			intake.Result{Refusal: recorded}},
		{"a merger's completion its receipt recovers is already recorded and leaves the key unmarked",
			corerun.Result[workflow.Effect]{},
			intake.Result{Refusal: recorded, Unspent: true}},
	} {
		result := corerun.Result[composed.WorkflowEffect]{At: c.result.At, Repeat: c.result.Repeat, Spent: c.result.Spent}
		for _, effect := range c.result.Effects {
			result.Effects = append(result.Effects, composed.WorkflowEffect{Part: composed.PartWorkflow, Issue: issueKey, Workflow: effect})
		}
		if got := workflowcore.CompletionResult(result, fact); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: the result = %+v (refusal %+v), want %+v (refusal %+v)", c.name, got, got.Refusal, c.want, c.want.Refusal)
		}
	}
}
