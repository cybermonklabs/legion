package workflow

import (
	"slices"
	"testing"
)

// While m, the merge task, verifies, nothing re-attests: t, a reviewer of x that passed, is held
// where the settle would rejoin it. It records why it waits (its wait is the verifying), so its next
// move, the end of that verifying, is read from the task; once m's verifying ends, the next settle
// rejoins t, which ends that wait. The copy states the hold in LackingRules.lean (RejoinRecordsHold,
// HeldRecorded), and Faults/HeldWithoutWait.lean refutes a hold that records no wait.
//
//   - unread: t passed with no run in the generation, so no read of its head can be asked; the
//     settle finishes x, and its last pass would rejoin t (rejoinsUnread).
//   - stale: x's own pull request merged at a new head x9, so t's join of x1 is stale; the
//     attestation settle would rejoin t.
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
				slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin }) {
				t.Fatalf("while m verifies t = %+v, m = %+v, effects %v; want t passed, not rejoined, waiting for m's verifying",
					task, m, kindsOf(effects))
			}

			got.Tasks[2].State = TaskDone
			after, effects := Step(got, NewSettle(500))
			if task := after.Tasks[1]; task.State != TaskRunning || task.Wait != WaitJoin ||
				!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" }) {
				t.Errorf("after m's verifying ended t = %+v, effects %v; want t rejoined, waiting for its join", task, kindsOf(effects))
			}
		})
	}
}

// verifyingWaitX is the copy's wX: x implements and passed at head; its own read of x1 stands.
func verifyingWaitX(head string) Task {
	return Task{ID: "x", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-x", Implements: true,
		Type: TypeImplementation}}, At: 1, State: TaskPassed, PassedHead: head, JoinedHead: head,
		JoinedInputs: []Input{{Key: "head:x", Head: "x1"}}, ReadComparedKnown: true, ReadCompared: []Input{}}
}

// verifyingWaitXMerged is the copy's wXMerged: x passed at x9, its own pull request merged to main there.
func verifyingWaitXMerged() Task {
	x := verifyingWaitX("x9")
	x.PullState, x.PullHead, x.PullRepo, x.PullNumber = PullRequestMerged, "x9", "o/r", 33
	return x
}

// verifyingWaitState is the copy's state: x as given; t reviews x, joined at x1 and passed at t1,
// with no run of it in the generation; m, which needs t, verifies at its merge, its own pull request
// merged to main at m1.
func verifyingWaitState(x Task) State {
	return State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true, RunningAgentsKnown: true,
		MovedAt:     100,
		PullRequest: PullRequest{State: PullRequestMerged, Head: "m1", Repo: "o/r", Number: 32, Task: "m"},
		Tasks: []Task{
			x,
			{ID: "t", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "LEG-7/reviewer", Attests: true, Type: TypeReview}},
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

// A running task the guard holds waits for the verifying too (LEGION's ruling (a)): r
// reviews x, runs and waits for its attestation at a step whose work stands and failed, so the
// settle would rejoin it (rejoinAttester's waiting case); while m verifies, r records that the
// verifying holds it, and no join is asked. Once m's verifying ends, the next settle gives r its
// attestation wait back (releaseVerifying) and rejoins it, as it would have without the hold: r
// waits for its join, and its join is asked. The control is the same state with m done from the
// start: the first settle rejoins r.
func TestARunningTaskTheVerifyingGuardHoldsWaitsForTheVerifyingAndRejoinsWhenItEnds(t *testing.T) {
	t.Parallel()
	joins := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "r" })
	}
	held, effects := Step(verifyingRunningState(TaskVerifying), NewSettle(400))
	if r := held.Tasks[1]; r.State != TaskRunning || r.Wait != WaitVerifying || joins(effects) {
		t.Fatalf("while m verifies r = %+v, effects %v; want r running, waiting for m's verifying, not rejoined", r, kindsOf(effects))
	}

	held.Tasks[2].State = TaskDone
	after, effects := Step(held, NewSettle(500))
	if r := after.Tasks[1]; r.State != TaskRunning || r.Wait != WaitJoin || r.At != 1 || !joins(effects) {
		t.Errorf("after m's verifying ended r = %+v, effects %v; want r rejoined at its step, waiting for its join", r, kindsOf(effects))
	}

	control, effects := Step(verifyingRunningState(TaskDone), NewSettle(400))
	if r := control.Tasks[1]; r.Wait != WaitJoin || !joins(effects) {
		t.Errorf("control, m done: r = %+v, effects %v; want r rejoined by the first settle", r, kindsOf(effects))
	}
}

// verifyingRunningState is verifyingWaitState with r in place of t: r reviews x, joined at x1, runs
// at its one step and waits for its attestation there, its reviewer's row completed with a failed
// verdict; m stands in the state given.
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

// While m verifies, the settle's last pass holds c, a passed task whose own head's read lacks a,
// where it would return it (returnLacking, settle.go): c records the verifying it waits for, so its
// next move is read from the task. Once m's verifying ends, the next settle gives c its wait back and
// returns it to its implementation step. The fault it catches is a return pass that skips the task
// with no wait recorded: c then stands passed with no next move while m verifies
// (TestVerifyingReturnsLackingTable checks the hold but reads the wait as none). The control is the
// same read once nothing verifies, where c returns at once.
func TestTheReturnPassRecordsTheVerifyingItHolds(t *testing.T) {
	t.Parallel()
	held, effects := Step(whileVerifying(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), true, "c"), NewSettle(100))
	if c := held.Tasks[1]; c.State != TaskPassed || c.Wait != WaitVerifying || c.Pass != 0 || len(effects) != 0 {
		t.Fatalf("c after a settle while m verifies = %+v, effects %v; want it passed, waiting for the verifying, nothing emitted",
			c, kindsOf(effects))
	}

	held.Tasks[2].State = TaskDone // m's verifying ends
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

// While m verifies, nothing returns an input, on the report path too: c, a tester that runs its step
// while m verifies (the record main's unguarded settle leaves, or a restart of c), reports a failure
// naming a, done and not on main. The return of an input holds wherever it comes from (returnInput),
// so a stays done and is owed no start. The fault it catches is a return that the settle's passes
// guard and the report's failure does not (the split: a back at its implementation while the issue
// verifies). The control is the same report once m is done: a returns.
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

func TestADeferredVerifyingRejoinKeepsNoAttesterOccupant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		verifying, occupant bool
		wantWait            string
	}{
		{"held with old occupancy", true, true, WaitVerifying},
		{"held without old occupancy", true, false, WaitVerifying},
		{"rejoin once verifying ends", false, true, WaitJoin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := State{Issue: "I", Generation: 3, LastEffect: 2, Attests: true, RunningAgentsKnown: true,
				Tasks: []Task{
					{ID: "a", At: 1, State: TaskPassed, Needs: []string{"b"}, Line: []LineStep{
						{Phase: Testing, Role: Tester, Agent: "tester", Claim: "I/tester", Attests: true},
						{Phase: Reviewing, Role: Reviewer, Agent: "reviewer", Claim: "I/reviewer", Together: true},
					}},
					{ID: "b", At: 2, State: TaskDone, PassedHead: "hb"},
				},
			}
			if tc.verifying {
				s.Tasks = append(s.Tasks, Task{ID: "v", State: TaskVerifying})
			}
			if tc.occupant {
				s.RunningAgents = []AgentOccupant{{Task: "a", Place: 2, Agent: "reviewer", ClaimAgent: "I/reviewer"}}
				s.Owed = []Owed{{Task: "a", Place: 2, Role: Reviewer, Claim: "I/reviewer", Effect: 2}}
			}
			got, effects := Step(s, NewSettle(4))
			if got.Tasks[0].Wait != tc.wantWait {
				t.Fatalf("attester wait = %q, want %q", got.Tasks[0].Wait, tc.wantWait)
			}
			if len(got.RunningAgents) != 0 {
				t.Errorf("attester waits for %q but keeps occupants %+v", got.Tasks[0].Wait, got.RunningAgents)
			}
			if tc.verifying && (!slices.Equal(s.Owed, got.Owed) || len(effects) != 0) {
				t.Errorf("the verifying hold changed owed starts or emitted effects: owes %+v, effects %v", got.Owed, kindsOf(effects))
			}
		})
	}
}

func TestAnIdleRunningAttesterStillReservesItsAgentWhileAnotherTaskVerifies(t *testing.T) {
	t.Parallel()
	s := verifyingWaitState(verifyingWaitXMerged())
	s.Tasks[1].State = TaskRunning
	s.RunningAgents = []AgentOccupant{{Task: "t", Place: 1, Agent: "reviewer", ClaimAgent: "LEG-7/reviewer"}}
	got, effects := Step(s, NewSettle(4))
	if got.Tasks[1].Wait != "" || !slices.Equal(got.RunningAgents, s.RunningAgents) {
		t.Errorf("idle attester: wait %q, occupants %+v, effects %v; want the existing running reservation", got.Tasks[1].Wait, got.RunningAgents, kindsOf(effects))
	}
}
