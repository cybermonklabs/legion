package workflow

import (
	"slices"
	"testing"
)

func TestCIFailureStartsOriginalImplementerBesideReview(t *testing.T) {
	for _, tc := range []struct {
		name, head, ciCase string
		ended, start       bool
	}{
		{name: "current finished job", head: "current", ciCase: "failure", ended: true, start: true},
		{name: "job still running", head: "current", ciCase: "not_completed"},
		{name: "agent result", head: "current", ended: true},
		{name: "previous commit", head: "old", ciCase: "failure", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Tasks: []Task{{ID: "a", State: TaskRunning, At: 2,
				PullHead: "current", PullState: PullRequestOpen, Line: []LineStep{
					{Phase: Implementing, Role: Implementer, Claim: "impl-claim", Implements: true},
					{Phase: Reviewing, Role: Reviewer, Claim: "review-claim", Attests: true},
				}}}, Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "impl-claim", Entry: 1},
				{Task: "a", Place: 2, Role: Reviewer, Claim: "review-claim", Entry: 1}},
				Tested: []TestedStates{statesHeld("a", tc.head, true, []string{"unit"},
					CheckState{Check: "unit", State: "no", Reason: "fail", CICase: tc.ciCase, Ended: tc.ended})}}
			next, effects := Step(s, NewSettle(10))
			if got := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == 1 && e.Owe.Claim == "impl-claim" && e.Owe.Entry == 2
			}); got != tc.start {
				t.Fatalf("start of original implementer = %t, want %t; effects: %+v", got, tc.start, effects)
			}
			if next.Tasks[0].At != 2 || slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectEndStep && e.Step.Task == "a" && e.Step.Place == 2
			}) {
				t.Fatalf("review was moved or ended: task %+v; effects %+v", next.Tasks[0], effects)
			}
			_, replay := Step(next, NewSettle(11))
			if slices.ContainsFunc(replay, func(e Effect) bool { return e.Kind == EffectOweTask }) {
				t.Fatalf("same evidence started another step: %+v", replay)
			}
		})
	}
}

func TestLastStepWaitsForDispatchToNameTheHeadsChecks(t *testing.T) {
	start := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Tasks: []Task{{
		ID: "a", State: TaskRunning, At: 1, PullHead: "head", PullState: PullRequestOpen,
		Line: []LineStep{{Phase: Testing, Role: Tester}, {Phase: Retro, Role: Implementer}},
	}}}
	st := &stepping{s: start}
	st.moveOn(0, Handoff{}, Notice{}, StepRecord{Task: "a", Place: 1, Role: Tester, Entry: 1})
	if got := st.s.Tasks[0]; got.Wait != WaitCI || got.At != 1 {
		t.Fatalf("the task moved past testing before Dispatch published its check set: %+v", got)
	}
	st.s.Tested = []TestedStates{statesHeld("a", "head", true, []string{})}
	st.settleCI()
	if got := st.s.Tasks[0]; got.Wait != "" || got.At != 2 {
		t.Fatalf("an explicitly empty check set did not release the pass: %+v", got)
	}
}

func TestACompletedInputCanBeAttestedWhileItsCIWaits(t *testing.T) {
	s := State{Issue: "LEG-7", Generation: 1, Attests: true, LeavesCI: true, Tasks: []Task{{
		ID: "a", State: TaskRunning, At: 1, PullHead: "head", PullState: PullRequestOpen,
		Line: []LineStep{{Phase: Implementing, Role: Implementer, Implements: true}},
	}}}
	st := &stepping{s: s}
	st.moveOn(0, Handoff{}, Notice{}, StepRecord{Task: "a", Place: 1, Role: Implementer, Entry: 1})
	st.finishAttested()
	if got := st.s.Tasks[0]; got.State != TaskPassed || got.PassedHead != "head" {
		t.Fatalf("the input must keep its implementation pass while CI stops it from becoming done: %+v", got)
	}
}
