package workflow

import "testing"

// A need lets a task start by R7 (LEGION's rule of 2026-12-17 23:11Z, item 2; the copy's needReady):
// b, which needs a and does not attest it, starts once a's work is on main where a merges by itself,
// and once a passed where it does not; t, whose one step tests and which needs a, attests a and
// starts once a passed its last step: its steps passed, it stands past them at its retro or its
// merge, or it waits at its merge's gate. The rule moved here from the engine's needsDone with the
// start itself (the settle's startReady).
//
// Its control: the rule of the release before, done or passed for every need, under which b starts
// once a merging a passed its steps, and t never starts while a waits at its gate or stands at its
// retro or its merge.
func TestANeedLetsATaskStartByR7(t *testing.T) {
	t.Parallel()
	merging := []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplA, Implements: true}, {Phase: Retro, Role: Implementer, Claim: cImplA},
		{Phase: Merging, Role: Merger, Claim: cMerger}}
	alone := merging[:1]
	b := Task{ID: "b", Needs: []string{"a"}, State: TaskRunning, Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplB, Implements: true}}}
	tt := Task{ID: "t", Needs: []string{"a"}, State: TaskRunning, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}}
	for _, tc := range []struct {
		name            string
		a               Task
		bStarts, tStart bool
	}{
		{name: "a merges by itself and passed its steps", a: Task{Line: merging, At: 1, State: TaskPassed}, tStart: true},
		{name: "a merges by itself and waits at its merge's gate", a: Task{Line: []LineStep{merging[0], merging[2]}, At: 1, State: TaskRunning, Wait: WaitAttestation}, tStart: true},
		{name: "a merges by itself and stands at its retro", a: Task{Line: merging, At: 2, State: TaskRunning}, tStart: true},
		{name: "a merges by itself and stands at its merge", a: Task{Line: merging, At: 3, State: TaskRunning}, tStart: true},
		{name: "a merges by itself and its own pull request merged", a: Task{Line: merging, At: 3, State: TaskDone, PullState: PullRequestMerged}, bStarts: true, tStart: true},
		{name: "a merges by nothing of its own and passed its steps", a: Task{Line: alone, At: 1, State: TaskPassed}, bStarts: true, tStart: true},
		{name: "a merges by itself and still runs its last step", a: Task{Line: merging, At: 1, State: TaskRunning}},
		{name: "a merges by itself and waits for attestation at no step", a: Task{Line: merging, State: TaskRunning, Wait: WaitAttestation}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.a
			a.ID = "a"
			s := State{Attests: true, Tasks: []Task{a, b, tt}}
			if got := needReady(s, b, a); got != tc.bStarts {
				t.Errorf("needReady(b, a) = %t, want %t", got, tc.bStarts)
			}
			if got := needReady(s, tt, a); got != tc.tStart {
				t.Errorf("needReady(t, a), t attesting a, = %t, want %t", got, tc.tStart)
			}
		})
	}
}
