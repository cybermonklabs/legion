package workflow

import (
	"slices"
	"testing"
)

func TestATaskTheVerifyingGuardHoldsWaitsForTheVerifying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		x    Task
	}{
		{name: "unread", x: verifyingWaitX("x1")},
		{name: "stale", x: verifyingWaitXMerged()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(verifyingWaitState(tc.x), NewSettle(400))
			task, m := got.Tasks[1], got.Tasks[2]
			if task.State != TaskPassed || task.Wait != "verifying" || m.State != TaskVerifying ||
				slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectStartCarriedTask }) {
				t.Fatalf("while m verifies t = %+v, m = %+v, effects %v; want t passed, not rejoined, waiting for m's verifying",
					task, m, kindsOf(effects))
			}

			got.Tasks[2].State = TaskDone
			after, effects := Step(got, NewSettle(500))
			if task := after.Tasks[1]; task.State != TaskRunning || task.Wait != "" ||
				!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectStartCarriedTask && e.CarriedTask == "t" }) {
				t.Errorf("after m's verifying ended t = %+v, effects %v; want t restarted without waiting", task, kindsOf(effects))
			}
		})
	}
}

func verifyingWaitX(head string) Task {
	return Task{ID: "x", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-x", Implements: true,
		Type: TypeImplementation, Agent: "writer-x"}}, At: 1, State: TaskPassed, PassedHead: head, JoinedHead: head,
		JoinedInputs: []Input{{Key: "head:x", Head: "x1"}}, ReadComparedKnown: true, ReadCompared: []Input{}}
}

func verifyingWaitXMerged() Task {
	x := verifyingWaitX("x9")
	x.PullState, x.PullHead, x.PullRepo, x.PullNumber = PullRequestMerged, "x9", "o/r", 33
	return x
}

func verifyingWaitState(x Task) State {
	return State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true, RunningAgentsKnown: true,
		MovedAt:     100,
		PullRequest: PullRequest{State: PullRequestMerged, Head: "m1", Repo: "o/r", Number: 32, Task: "m"},
		Tasks: []Task{
			x,
			{ID: "t", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "LEG-7/reviewer", Attests: true, Type: TypeReview, Agent: "reviewer-t"}},
				At: 1, State: TaskPassed, Needs: []string{"x"}, PassedHead: "t1", JoinedHead: "t1",
				JoinedInputs: []Input{{Key: "x", Head: "x1"}}},
			{ID: "m", Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-m", Implements: true, Type: TypeImplementation},
				{Phase: Merging, Role: Merger, Claim: "LEG-7/merger"}},
				At: 2, State: TaskVerifying, Needs: []string{"t"}, PassedHead: "m1", JoinedHead: "m1",
				PullState: PullRequestMerged, PullHead: "m1", PullRepo: "o/r", PullNumber: 32},
		},
		Evidence: []Attestation{{Task: "x", Attester: "t", Position: 1, Verdict: VerdictPass, SourceHead: "x1", ReadHead: "t1"}},
	}
}

func TestARunningTaskTheVerifyingGuardHoldsWaitsForTheVerifyingAndRejoinsWhenItEnds(t *testing.T) {
	t.Parallel()
	joins := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectStartCarriedTask && e.CarriedTask == "r" })
	}
	held, effects := Step(verifyingRunningState(TaskVerifying), NewSettle(400))
	if r := held.Tasks[1]; r.State != TaskRunning || r.Wait != WaitVerifying || joins(effects) {
		t.Fatalf("while m verifies r = %+v, effects %v; want r running, waiting for m's verifying, not rejoined", r, kindsOf(effects))
	}

	held.Tasks[2].State = TaskDone
	after, effects := Step(held, NewSettle(500))
	if r := after.Tasks[1]; r.State != TaskRunning || r.Wait != "" || r.At != 1 || !joins(effects) {
		t.Errorf("after m's verifying ended r = %+v, effects %v; want r restarted at its step without waiting", r, kindsOf(effects))
	}

	control, effects := Step(verifyingRunningState(TaskDone), NewSettle(400))
	if r := control.Tasks[1]; r.Wait != "" || !joins(effects) {
		t.Errorf("control, m done: r = %+v, effects %v; want r rejoined by the first settle", r, kindsOf(effects))
	}
}

func verifyingRunningState(m TaskState) State {
	s := verifyingWaitState(verifyingWaitX("x1"))
	s.Tasks[1] = Task{ID: "r", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "LEG-7/reviewer", Attests: true, Type: TypeReview}},
		At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"x"}, JoinedHead: "x1",
		JoinedInputs: []Input{{Key: "x", Head: "x1"}}}
	s.Tasks[2].Needs = []string{"r"}
	s.Tasks[2].State = m
	s.Rows = []Row{{Task: "r", Place: 1, Role: Reviewer, Claim: "LEG-7/reviewer", Commit: "r1", Verdict: VerdictFail, Completed: 300}}
	s.Evidence = nil
	return s
}

func TestTheReturnPassRecordsTheVerifyingItHolds(t *testing.T) {
	t.Parallel()
	held, effects := Step(whileVerifying(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), true, "c"), NewSettle(100))
	if c := held.Tasks[1]; c.State != TaskPassed || c.Wait != WaitVerifying || c.Pass != 0 || len(effects) != 0 {
		t.Fatalf("c after a settle while m verifies = %+v, effects %v; want it passed, waiting for the verifying, nothing emitted",
			c, kindsOf(effects))
	}

	held.Tasks[2].State = TaskDone
	after, effects := Step(held, NewSettle(200))
	c := after.Tasks[1]
	if c.State != TaskRunning || c.At != 1 || c.Pass != 1 || c.Wait == WaitVerifying ||
		!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Task == "c" }) {
		t.Errorf("c after the settle once m's verifying ended = %+v, effects %v; want it returned to its implementation step, its start owed",
			c, kindsOf(effects))
	}

	control, effects := Step(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), NewSettle(100))
	if c := control.Tasks[1]; c.State != TaskRunning || c.At != 1 || c.Pass != 1 || c.Wait == WaitVerifying {
		t.Errorf("control, nothing verifying: c = %+v, effects %v; want it returned at once", c, kindsOf(effects))
	}
}

func TestAFailureReportReturnsNoInputWhileATaskVerifies(t *testing.T) {
	t.Parallel()
	for _, verifying := range []bool{true, false} {
		name := "m verifies"
		if !verifying {
			name = "control: m done"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := whileVerifying(doneAttesting(PullRequestOpen, PullRequestOpen), false, "c")
			if !verifying {
				s.Tasks[len(s.Tasks)-1].State = TaskDone
			}
			got, effects := Step(s, NewReport(200, cFails("a")))
			a := taskIn(t, got, "a")
			returned := a.State == TaskRunning || slices.Contains(owedTasks(effects), "a")
			if verifying && (returned || a.State != TaskDone) {
				t.Errorf("while m verifies, c's failure moved a: a = %s at %d, pass %d, owed %v; want it done, owed nothing",
					a.State, a.At, a.Pass, owedTasks(effects))
			}
			if !verifying && !returned {
				t.Errorf("control: with nothing verifying, c's failure did not return a: a = %+v", a)
			}
		})
	}
}
