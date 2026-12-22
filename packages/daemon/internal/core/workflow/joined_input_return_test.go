package workflow

import (
	"reflect"
	"testing"
)

// The implementer needs the failure reason even if another member starts last.
//
// Planted control: TestAFailureRevokesADoneInputNotOnMain is the same revocation of an input that
// joins nothing, where the implementer's start is the entry's one start.
func TestARevokedInputOfAJoinedImplementationTellsTheImplementerWhy(t *testing.T) {
	t.Parallel()
	s := doneAttesting(PullRequestOpen, PullRequestOpen)
	changeTask(t, &s, "a", func(a *Task) {
		a.Line = append(implementing(cImplA), LineStep{Phase: StepPhase, Role: "checker", Claim: "a-checker", Together: true})
	})
	got, effects := Step(s, NewReport(200, cFails("a")))
	if a := taskIn(t, got, "a"); a.State != TaskRunning || a.At != 1 || a.Pass != 1 {
		t.Fatalf("input a is %s at place %d, pass %d; want it running at its implementation step, pass 1 (effects %s)",
			a.State, a.At, a.Pass, encoded(effects))
	}
	why := FailedInput{Task: "c", Place: 1, Input: "a", Head: "a1"}
	starts := map[int64]Owe{}
	for _, f := range effects {
		if (f.Kind == EffectOweTask || f.Kind == EffectAwaitAgent) && f.Owe.Task == "a" {
			starts[f.Owe.Place] = f.Owe
		}
	}
	impl, ok := starts[1]
	if !ok || len(starts) != 2 {
		t.Fatalf("the return starts a at places %v, want both members of its group, 1 and 2 (effects %s)", keysOf(starts), encoded(effects))
	}
	if impl.Role != Implementer || !impl.MovedBack || !reflect.DeepEqual(impl.Failed, why) {
		t.Fatalf("a's implementer's start is %+v, want it moved back and failed %+v (effects %s)", impl, why, encoded(effects))
	}
}

// keysOf is the places of starts, in no order.
func keysOf(starts map[int64]Owe) []int64 {
	var places []int64
	for p := range starts {
		places = append(places, p)
	}
	return places
}
