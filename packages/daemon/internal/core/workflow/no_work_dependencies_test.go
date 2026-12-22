package workflow

import "testing"

func TestNoWorkNeedsDoNotSupplyAPassedHead(t *testing.T) {
	t.Parallel()
	a := noWorkIssue(true).Tasks[0]
	a.PassedHead = "h1"
	b := Task{ID: "b", Needs: []string{"a"}}
	if inputs, ready := joinInputs([]Task{a, b}, b); ready || len(inputs) != 0 {
		t.Fatalf("join before a passes = %+v, ready %t; want no input and not ready", inputs, ready)
	}
	a.State = TaskDone
	if inputs, ready := joinInputs([]Task{a, b}, b); !ready || len(inputs) != 0 {
		t.Fatalf("join after a passes = %+v, ready %t; want ready with no input", inputs, ready)
	}
}

func TestNoWorkSignOffDoesNotInheritAnOldPullRequest(t *testing.T) {
	t.Parallel()
	s := noWorkIssue(true)
	s.Tasks[0].PullState = PullRequestOpen
	s.Tasks[0].PullHead = "old"
	next, effects := Step(s, NewSignOff(300, "a"))
	if got := next.Tasks[0].State; got != TaskDone {
		t.Errorf("no-work task after sign-off = %s, want done", got)
	}
	if next.OwnState != ownStateVerifying || countKind(effects, EffectVerifyUnmerged) != 1 {
		t.Errorf("issue = %q with effects %s, want one move to verifying", next.OwnState, encoded(effects))
	}
}
