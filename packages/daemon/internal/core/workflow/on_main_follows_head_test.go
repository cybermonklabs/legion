package workflow

import "testing"

// The loader computes PassedHeadOnMain from the task's passed head (WF-OM1), so a pass that records
// a new passed head drops it: the new head holds work the old one did not (ProgressProof's
// control_flag_outlives_head; the copy's FlagOutlivesHead). The state is the copy's
// Witnesses/RevokeInputs doneOut: t's tester failed naming a, which went back to its
// implementation step at passed head a1, and a person merged a1 to main outside a's own pull
// request. The control passes a again at a1, where the fact stays.
func TestAPassAtANewHeadDropsTheOnMainFact(t *testing.T) {
	t.Parallel()
	fail := attesterFail("t", cTester, 1, "t1", []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}, []string{"a"})
	back, _ := Step(integrationOverDone(TaskDone), NewReport(200, fail))
	changeTask(t, &back, "a", func(a *Task) { a.PassedHeadOnMain = true })
	if a := taskIn(t, back, "a"); a.State != TaskRunning || a.At != 1 || a.PassedHead != "a1" || !onMain(a) {
		t.Fatalf("input a is %s at place %d, passed head %s, on main %v; want it back at its implementation step at a1, on main",
			a.State, a.At, a.PassedHead, onMain(a))
	}
	for _, c := range []struct {
		head string
		want bool
	}{{"a2", false}, {"a1", true}} {
		pass := Report{Key: "a-pass-" + c.head, Claim: cImplA, Role: Implementer, Task: "a", Generation: 3, Serving: 3,
			Entry: 2, Commit: c.head, Summary: "fixed", Body: `{"head":"` + c.head + `"}`,
			Record: "rec-a", Version: 1, Session: "s-impl"}
		input := with(back, func(s *State) {
			s.PullRequest = PullRequest{State: PullRequestOpen, Head: c.head, Number: 13, Task: "a"}
			changeTask(t, s, "a", func(a *Task) { a.PullState, a.PullHead = PullRequestOpen, c.head })
		})
		got, _ := Step(input, NewReport(400, pass))
		a := taskIn(t, got, "a")
		if a.State != TaskPassed || a.PassedHead != c.head || a.PassedHeadOnMain != c.want {
			t.Errorf("passed at %s, input a is %s at passed head %s with PassedHeadOnMain %v; want passed at %s with %v",
				c.head, a.State, a.PassedHead, a.PassedHeadOnMain, c.head, c.want)
		}
	}
}
