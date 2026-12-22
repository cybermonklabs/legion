package workflow

import (
	"slices"
	"testing"
)

// The owner's sign-off of an acceptance is of one visit of the task to it. The store keeps a
// sign-off until the place's next run starts or the move into merging takes it, and the loader
// presents it as the acceptance's row completed (corerun/workflowcore's signOffRows). A task that
// comes back into an acceptance the owner signed off on an earlier visit stands there unsigned: the
// earlier visit's completion moves it nowhere, and a sign-off of this visit moves it on.

// acceptTesterLine is a line with a step after the owner's acceptance: the implementer, the
// acceptance, the tester.
func acceptTesterLine() []LineStep {
	return []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Accepting, Role: Architect, Claim: owner, Owner: true},
		{Phase: Testing, Role: Tester, Claim: cTester},
	}
}

// testedPastAcceptance is task a of LEG-7, a plan that does not attest, on acceptTesterLine at its
// tester's place 3, running, the tester's first entry given. The owner signed the acceptance at
// place 2 off at 150 on an earlier head. That sign-off still stands in the store, but the
// accepted step now records h2.
func testedPastAcceptance() State {
	implemented := implementedRow()
	implemented.Place = 1
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 160,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"},
		Tasks:       []Task{{ID: "a", Line: acceptTesterLine(), At: 3, State: TaskRunning}},
		Runs:        []Run{run(1, Implementer, cImplementer, 1), {Task: "a", Place: 2, Role: Architect, Claim: owner}, run(3, Tester, cTester, 1)},
		Rows:        []Row{implemented, {Task: "a", Place: 2, Role: Architect, Completed: 150, Commit: "first-accepted-head"}},
	}
}

// returnedToAcceptance is testedPastAcceptance once its tester failed at 200, naming the acceptance,
// place 2, to return to, with the effects of that step.
func returnedToAcceptance(t *testing.T) (State, []Effect) {
	t.Helper()
	start := testedPastAcceptance()
	if rowAt(start.Rows, "a", 2, Architect).Completed == 0 || SignedOff(start, start.Tasks[0]) {
		t.Fatalf("the start holds no completed acceptance row of the earlier visit, or stands signed off at the tester: this case proves nothing")
	}
	fail := testerReport(func(r *Report) {
		r.Key = "tester-fail-to-acceptance"
		r.Verdict, r.Summary, r.Body, r.ReturnTo = VerdictFail, "tests fail", failBody, 2
	})
	return Step(start, NewReport(200, fail))
}

// endsAcceptance says whether effects end a run of task's acceptance at place.
func endsAcceptance(effects []Effect, task string, place int64) bool {
	return slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Task == task && e.Step.Place == place && e.Step.Role == Architect
	})
}

// A tester's fail that names the acceptance it passed returns the task into that acceptance, where
// it waits for the owner: the entry clears the acceptance's completion of the earlier visit, so the
// step's own settle does not read that sign-off as this visit's and move the task on to its tester
// again, and the acceptance's run does not end.
func TestAReturnIntoASignedOffAcceptanceLeavesTheTaskThere(t *testing.T) {
	t.Parallel()
	next, effects := returnedToAcceptance(t)
	if a := next.Tasks[0]; a.At != 2 || a.State != TaskRunning || a.Wait != "" {
		t.Fatalf("the tester's fail to the acceptance left task a at %d (%s, wait %q), want it running at its acceptance, 2, with no wait: the earlier visit's sign-off moved it on\n%s",
			a.At, a.State, a.Wait, encoded(effects))
	}
	if endsAcceptance(effects, "a", 2) {
		t.Errorf("the tester's fail to the acceptance ended the acceptance's run: %s; want no end of it, as no sign-off of this visit came", encoded(effects))
	}
	if row := rowAt(next.Rows, "a", 2, Architect); row.Completed != 0 || row.Commit != "" {
		t.Errorf("the acceptance's row after the return = %+v, want no completion or commit from the earlier visit", row)
	}
}

// The control of the return: once the task stands at the acceptance it re-entered, the owner's
// sign-off of this visit moves it on to its tester and ends the acceptance's run.
func TestAFreshSignOffMovesATaskReturnedIntoItsAcceptance(t *testing.T) {
	t.Parallel()
	returned, _ := returnedToAcceptance(t)
	if a := returned.Tasks[0]; a.At != 2 || a.Wait != "" {
		t.Fatalf("the return left task a at %d, wait %q, not waiting at its acceptance, 2: this control proves nothing", a.At, a.Wait)
	}
	signed, effects := Step(returned, NewSignOff(300, "", "h2"))
	if a := signed.Tasks[0]; a.At != 3 || !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Task == "a" && e.Step.Place == 2 && e.Step.Role == Architect && e.Step.Commit == "h2"
	}) {
		t.Errorf("the new sign-off at h2 left task a at %d and answered %s; want it at its tester, 3, with its acceptance ended at h2",
			a.At, encoded(effects))
	}
}

// A task whose only step is the owner's acceptance, signed off and passed, is joined again when its
// input passes at a new head (rejoinAttester), which sends it back into its acceptance. Once that
// join ends, the settle leaves it at its acceptance: the sign-off of the visit before the rejoin is
// no sign-off of this visit. Its control: the owner's sign-off after the join ends moves it on.
func TestARejoinedAcceptanceWaitsForAFreshSignOff(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	accept := LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true}
	start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100,
		Tasks: []Task{
			{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskPassed, Pass: 1, PassedHead: "a2", JoinedHead: "a2",
				JoinedInputs: []Input{{Key: "head:a", Head: "a2"}}},
			{ID: "c", Line: []LineStep{accept}, At: 1, State: TaskPassed, Needs: []string{"a"}, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1},
		},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: Architect, Claim: owner}},
		Rows: []Row{{Task: "c", Place: 1, Role: Architect, Completed: 150}},
	}
	rejoined, effects := Step(start, NewSettle(200))
	if c := rejoined.Tasks[1]; c.At != 1 || c.State != TaskRunning || c.Wait != WaitJoin || c.JoinAttempt != 2 ||
		!slices.Contains(kindsOf(effects), EffectJoin) {
		t.Fatalf("the settle left c at %d (%s, wait %q, attempt %d) with %v, want it joined again at its acceptance at attempt 2: this case proves nothing",
			c.At, c.State, c.Wait, c.JoinAttempt, kindsOf(effects))
	}
	// The join ends as the engine's join writes it: the wait gone, the join holding a at a2.
	joined := with(rejoined, func(s *State) {
		s.Tasks[1].Wait, s.Tasks[1].JoinedHead, s.Tasks[1].JoinedInputs = "", "a2", []Input{{Key: "a", Head: "a2"}}
	})
	if !joinedCurrent(joined.Tasks, joined.Tasks[1]) {
		t.Fatalf("c's join is not current once it ended: this case proves nothing")
	}
	settled, effects := Step(joined, NewSettle(300))
	if c := settled.Tasks[1]; c.At != 1 || c.State != TaskRunning || c.Wait != "" || endsAcceptance(effects, "c", 1) {
		t.Errorf("the settle after the join ended left c at %d (%s, wait %q) and answered %s, want it running at its acceptance, 1, waiting for a sign-off of this visit: the sign-off before the rejoin moved it on",
			c.At, c.State, c.Wait, encoded(effects))
	}
	signed, effects := Step(joined, NewSignOff(310, "c", "a2"))
	if c := signed.Tasks[1]; !stepsPassed(c) || !endsAcceptance(effects, "c", 1) {
		t.Errorf("control: the sign-off after the join ended left c %s at %d and answered %s, want it passed, its acceptance's run ended",
			c.State, c.At, encoded(effects))
	}
}
