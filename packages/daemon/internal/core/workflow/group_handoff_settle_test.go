package workflow

import (
	"slices"
	"testing"
)

func TestGroupedHandOffSettlesOldSiblingRunsBeforeRestarting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		oldRun bool
	}{
		{name: "current-generation sibling run without an owe", oldRun: true},
		{name: "no sibling run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := State{Issue: "L-7", Generation: 3, LastEffect: 5, RunningAgentsKnown: true,
				Tasks: []Task{{ID: "a", At: 1, State: TaskRunning, Wait: WaitAttestation, Line: []LineStep{
					{Role: Tester, Phase: Testing, Claim: "t", Agent: "x"},
					{Role: Reviewer, Phase: Reviewing, Claim: "r", Agent: "y", Together: true},
				}}}}
			if tc.oldRun {
				s.OpenRuns = []OpenRun{{Task: "a", Generation: 3, Place: 2, Role: Reviewer, Claim: "r", Entry: 1}}
			}
			next, effects := Step(s, NewAwaitAgent(200, Owe{Task: "a", Place: 1, Role: Tester, Phase: Testing, Claim: "t"}))
			var starts []int64
			var ends []StepRecord
			for _, effect := range effects {
				switch effect.Kind {
				case EffectOweTask:
					starts = append(starts, effect.Owe.Place)
				case EffectEndStep:
					ends = append(ends, effect.Step)
				}
			}
			if !slices.Equal(starts, []int64{1, 2}) || len(next.OpenRuns) != 0 || next.Tasks[0].Wait != "" ||
				len(next.RunningAgents) != 2 || next.RunningAgents[0].Place != 1 || next.RunningAgents[1].Place != 2 {
				t.Fatalf("group hand-off: starts=%v, runs=%+v, wait=%q, occupants=%+v; want both new starts and occupants, no old run or wait",
					starts, next.OpenRuns, next.Tasks[0].Wait, next.RunningAgents)
			}
			if tc.oldRun {
				want := StepRecord{Task: "a", Generation: 3, Place: 2, Role: Reviewer, Claim: "r", Entry: 1, Result: ResultStopped}
				if len(ends) != 1 || ends[0] != want || effects[0].Kind != EffectEndStep {
					t.Fatalf("group hand-off ends=%+v, want a single stop of %+v before any new start", ends, want)
				}
			} else if len(ends) != 0 {
				t.Fatalf("run-free hand-off produced ends: %+v", ends)
			}
			wantKinds := []EffectKind{EffectOweTask, EffectOpen, EffectOweTask, EffectOpen}
			if tc.oldRun {
				wantKinds = append([]EffectKind{EffectEndStep}, wantKinds...)
			}
			if len(effects) != len(wantKinds) {
				t.Fatalf("effects = %+v, want kinds %v including both opens", effects, wantKinds)
			}
			for i, kind := range wantKinds {
				if effects[i].Kind != kind || int64(effects[i].ID) != int64(6+i) {
					t.Fatalf("effect %d = %+v, want %s at id %d", i, effects[i], kind, 6+i)
				}
			}
		})
	}
}

func TestGroupedHandOffKeepsOwesOfASkippedMember(t *testing.T) {
	t.Parallel()
	owes := []Owed{
		{Effect: 4, Task: "a", Place: 2, Role: Reviewer, Claim: "r", Entry: 1},
		{Effect: 5, Task: "a", Place: 2, Role: Implementer, Claim: "i", Entry: 1},
	}
	s := State{Issue: "L-7", Generation: 3, LastEffect: 5, RunningAgentsKnown: true, Owed: owes,
		Tasks: []Task{{ID: "a", At: 1, State: TaskRunning, Wait: WaitAttestation, Line: []LineStep{
			{Role: Tester, Phase: Testing, Claim: "t", Agent: "x"},
			{Role: Reviewer, Phase: Reviewing, Claim: "r", Agent: "y", Together: true},
		}}}}
	next, effects := Step(s, NewAwaitAgent(200, Owe{Task: "a", Place: 1, Role: Tester, Phase: Testing, Claim: "t"}))
	if len(next.Owed) != 3 || !slices.Equal(next.Owed[:2], owes) || next.Owed[2].Place != 1 {
		t.Fatalf("hand-off owes = %+v, want both old sibling owes kept and only one new owe at the lead", next.Owed)
	}
	if len(effects) != 2 || effects[0].Kind != EffectOweTask || effects[1].Kind != EffectOpen {
		t.Fatalf("hand-off effects = %+v, want only the lead's owe and open", effects)
	}
}
