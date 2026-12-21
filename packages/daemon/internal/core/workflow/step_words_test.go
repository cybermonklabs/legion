package workflow

import "testing"

// A fail that names the owner's acceptance after its step is refused in the engine's words
// (returnStep with failReport, workflow/line.go:811-838 at origin/main 2847aebb), which name that
// step by its plan's word, acceptance, and not by its line's role, the architect (stepWord). The
// control is the step before the owner's: the tester's own step, named by its role either way.
func TestAFailNamesTheOwnersAcceptanceByItsPlanWord(t *testing.T) {
	t.Parallel()
	task := Task{ID: "a", At: 3, State: TaskRunning, Line: []LineStep{
		{Phase: Planning, Role: Planner, Claim: cPlanner},
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Testing, Role: Tester, Claim: cTester},
		{Phase: Accepting, Role: Architect, Claim: owner, Type: "acceptance", Owner: true},
	}}
	const want = "returnTo is 4, and step 4 (acceptance) of task a of LEG-7 is not before step 3 (tester), the step that failed; " +
		"send the fail again naming an earlier step, or without returnTo; this report moved nothing"
	if got := returnRefusal(issueKey, task, 3, Testing, 4); got != want {
		t.Errorf("the tester's fail naming the owner's acceptance is refused\n%q\nwant\n%q", got, want)
	}
	const control = "returnTo is 3, and step 3 (tester) of task a of LEG-7 is not before step 3 (tester), the step that failed; " +
		"send the fail again naming an earlier step, or without returnTo; this report moved nothing"
	if got := returnRefusal(issueKey, task, 3, Testing, 3); got != control {
		t.Errorf("the tester's fail naming its own step is refused\n%q\nwant\n%q", got, control)
	}
}
