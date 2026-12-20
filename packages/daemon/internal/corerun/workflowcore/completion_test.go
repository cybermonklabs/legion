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
	taken := workflow.Effect{ID: 3, Kind: workflow.EffectRefuse, Refuse: workflow.Refusal{Status: 409, Code: workflowcore.AlreadyRecordedCode, Words: "taken"}}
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
		{"a merger's completion its receipt recovers is the step's already recorded refusal and leaves the key unmarked",
			corerun.Result[workflow.Effect]{Effects: []workflow.Effect{taken}},
			intake.Result{Refusal: &intake.Refusal{Status: 409, Code: workflowcore.AlreadyRecordedCode, Message: "taken"}, Unspent: true}},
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

// A merger's completion sent again from a claim that serves no run, whose receipt says the core took
// it in this generation while its task waits in verifying, is the step's own 409
// HANDOFF_ALREADY_RECORDED refusal and leaves its key unspent; the completion's result carries that
// refusal, its words among it, and leaves the fact's key unmarked. An unspent apply with no effect is
// no answer of its own: only a repeat of a spent key is already recorded without a refusal.
func TestAMergersRepeatItsReceiptHoldsIsTheStepsUnspentAlreadyRecordedRefusal(t *testing.T) {
	t.Parallel()
	if answer := workflowcore.AnswerOf(corerun.Result[composed.WorkflowEffect]{}); answer != (workflowcore.Answer{}) {
		t.Errorf("an unspent apply with no effect is answered %+v, want no answer: only a repeat is already recorded without a refusal", answer)
	}
	const merger = "legion-legion-legion-208-merger"
	s := workflow.State{Issue: issueKey, Generation: 7, LastEffect: 4,
		Tasks: []workflow.Task{{ID: "merge", At: 1, State: workflow.TaskVerifying,
			Line: []workflow.LineStep{{Phase: workflow.Merging, Role: workflow.Merger, Claim: merger}}}},
		Applied:  []workflow.Applied{{Key: "handoff:LEGION-208:7:7:7:merger:merging:merge:0:1:m1:"}},
		Receipts: []workflow.MergerReceipt{{Claim: merger, Commit: "m1", Generation: 7, Entry: 1}}}
	repeat := workflow.Report{Key: "handoff:LEGION-208:7:0:7:merger:merging:merge:0:1:m1:", Claim: merger,
		Role: workflow.Merger, Task: "merge", Generation: 7, Commit: "m1", ClaimHolds: "this claim holds no task at all"}
	event := workflow.NewReport(0, repeat)
	next, effects := workflow.Step(s, event)
	const words = "this completion of LEGION-208 was already received: the daemon recorded it as the merger's completion of generation 7; this call changed nothing"
	want := []workflow.Effect{{ID: 5, Kind: workflow.EffectRefuse,
		Refuse: workflow.Refusal{Status: 409, Code: workflowcore.AlreadyRecordedCode, Words: words}}}
	if !reflect.DeepEqual(effects, want) {
		t.Fatalf("the merger's repeat emitted %+v, want the one refusal %+v", effects, want)
	}
	spent := workflowcore.Core{}.Spent(event, s, next)
	if spent || !reflect.DeepEqual(next.Applied, s.Applied) {
		t.Fatalf("the merger's repeat left Applied %+v and spent its key %v, want Applied %+v and the key unspent", next.Applied, spent, s.Applied)
	}
	result := corerun.Result[composed.WorkflowEffect]{Spent: spent,
		Effects: []composed.WorkflowEffect{{Part: composed.PartWorkflow, Issue: issueKey, Workflow: effects[0]}}}
	fact := intake.HandoffComplete{Issue: issueKey, Role: claim.RoleMerger, Claim: merger, Task: "merge", Generation: 7, Commit: "m1"}
	wantResult := intake.Result{Refusal: &intake.Refusal{Status: 409, Code: workflowcore.AlreadyRecordedCode, Message: words}, Unspent: true}
	if got := workflowcore.CompletionResult(result, fact); !reflect.DeepEqual(got, wantResult) {
		t.Errorf("the merger's repeat's result = %+v (refusal %+v), want %+v (refusal %+v)", got, got.Refusal, wantResult, wantResult.Refusal)
	}
}
