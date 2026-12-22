package workflow

import "testing"

// Line steps of the return cases: Legion's roles at their phases, the implementer's of the type
// implementation, and roles a plan defines, which run as step: coder of the type implementation,
// checker and linter of the type testing.
var (
	rpPlanner     = LineStep{Phase: Planning, Role: Planner}
	rpImplementer = LineStep{Phase: Implementing, Role: Implementer, Implements: true}
	rpTester      = LineStep{Phase: Testing, Role: Tester}
	rpReviewer    = LineStep{Phase: Reviewing, Role: Reviewer}
	rpAcceptance  = LineStep{Phase: Accepting, Role: Architect, Owner: true}
	rpCoder       = LineStep{Phase: StepPhase, Role: "coder", Implements: true}
	rpChecker     = LineStep{Phase: StepPhase, Role: "checker"}
	rpLinter      = LineStep{Phase: StepPhase, Role: "linter"}
)

// waitingAt is task a awaiting its children at place at of the line of steps, then the retro and
// the merge: the task whose held start the return out of awaiting_children takes back.
func waitingAt(at int64, steps ...LineStep) Task {
	line := append(append([]LineStep{}, steps...), LineStep{Phase: Retro, Role: Implementer}, LineStep{Phase: Merging, Role: Merger})
	return Task{ID: "a", At: at, State: TaskAwaitingChildren, Line: line}
}

// The texts of a wait on children name the place the engine's return takes the held start to
// (workflow's Walk.returnPlace): the step right after the last step of the type implementation at
// or before the held place, for a held testing, reviewing, step or accepting; the held place itself
// where that place is of the type implementation or none stands at or before it. The cases are the
// engine's (return_place_test.go), with the same expectations. A rule keyed on the first implementing
// phase names the first tester for the repeated implementer's reviewer and acceptance, the held start
// for every plan whose implementation is a role the plan defines, and the review before a held
// custom implementation; one on the first step of the type implementation names the checker for the
// mixed plan's reviewer; and one on the task's last such step names a reviewer before it as itself.
func TestTheWaitNamesTheReturnAfterTheLastImplementationStepAtOrBeforeIt(t *testing.T) {
	t.Parallel()
	today := []LineStep{rpPlanner, rpImplementer, rpTester, rpReviewer, rpAcceptance}
	repeated := []LineStep{rpImplementer, rpTester, rpImplementer, rpReviewer, rpAcceptance}
	mixed := []LineStep{rpImplementer, rpChecker, rpCoder, rpLinter, rpReviewer}
	customLater := []LineStep{rpImplementer, rpReviewer, rpCoder, rpChecker}
	earlyAcceptance := []LineStep{rpAcceptance, rpImplementer, rpReviewer, rpAcceptance}
	earlyCustom := []LineStep{rpAcceptance, rpCoder, rpReviewer, rpAcceptance}
	for _, tc := range []struct {
		name string
		t    Task
		want int64
	}{
		{"today's line, a held testing", waitingAt(3, today...), 3},
		{"today's line, a held reviewing", waitingAt(4, today...), 3},
		{"today's line, a held accepting", waitingAt(5, today...), 3},
		{"today's line, a held planning", waitingAt(1, today...), 1},
		{"today's line, a held implementing", waitingAt(2, today...), 2},
		{"no tester step, a held reviewing", waitingAt(2, rpImplementer, rpReviewer), 2},
		{"no tester step, a held accepting", waitingAt(3, rpImplementer, rpReviewer, rpAcceptance), 2},
		{"the reviewer before the tester, a held testing", waitingAt(3, rpImplementer, rpReviewer, rpTester, rpAcceptance), 2},
		{"no step between the implementer's and a held accepting", waitingAt(2, rpImplementer, rpAcceptance), 2},
		{"no implementation step", waitingAt(2, rpReviewer, rpAcceptance), 2},
		{"the held start before the implementer's", waitingAt(1, rpReviewer, rpImplementer, rpTester), 1},
		{"a repeated implementer, the tester between them held", waitingAt(2, repeated...), 2},
		{"a repeated implementer, the reviewer after the second held", waitingAt(4, repeated...), 4},
		{"a repeated implementer, the acceptance held", waitingAt(5, repeated...), 4},
		{"a custom implementation, the reviewer held", waitingAt(3, rpCoder, rpTester, rpReviewer), 2},
		{"a custom implementation, the acceptance held", waitingAt(3, rpCoder, rpReviewer, rpAcceptance), 2},
		{"a custom implementation after the implementer, the reviewer held", waitingAt(5, mixed...), 4},
		{"a custom implementation after the implementer, the checker before it held", waitingAt(2, mixed...), 2},
		{"a custom implementation held at its own place", waitingAt(3, customLater...), 3},
		{"a custom implementation later, the reviewer before it held", waitingAt(2, customLater...), 2},
		{"a custom implementation later, the checker after it held", waitingAt(4, customLater...), 4},
		{"a custom implementation right after the implementer, held", waitingAt(2, rpImplementer, rpCoder, rpChecker), 2},
		{"a custom implementation last, the reviewer before it held", waitingAt(3, rpImplementer, rpTester, rpReviewer, rpCoder), 2},
		{"an acceptance before the implementer's, held", waitingAt(1, earlyAcceptance...), 1},
		{"an acceptance after the implementer's and the reviewer, held", waitingAt(4, earlyAcceptance...), 3},
		{"an acceptance before a custom implementation, held", waitingAt(1, earlyCustom...), 1},
		{"an acceptance after a custom implementation and the reviewer, held", waitingAt(4, earlyCustom...), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := childrenReturnPlace(tc.t); got != tc.want {
				t.Fatalf("the return of the start held at place %d = place %d, want %d", tc.t.At, got, tc.want)
			}
		})
	}
}

// The move back's refusal over a waiting parent and the notice of the wait say where the return
// goes by the same rule (childrenReturnPlace). The repeated implementer's held reviewing goes back
// to itself, so neither names the first tester; the mixed plan's held reviewing goes back to the
// linter's step, after the coder's, so neither names the checker's; and a held custom implementation
// goes back to itself, so neither names the review before it.
func TestTheWaitsTextsNameTheReturnAfterTheLastImplementationStep(t *testing.T) {
	t.Parallel()
	const (
		cause    = "the tester completed testing"
		merged   = ", the start it holds, if its pull request merged during the wait (a merge into another issue's branch is no merge of it)"
		meantime = " unless its pull request merged meanwhile (a merge into another issue's branch is no merge of it)"
	)
	for _, tc := range []struct {
		name, held, refusal, back string
		t                         Task
	}{
		{"a repeated implementer, the reviewer after the second held", "reviewing",
			"goes back to reviewing, the start it holds, by itself", "",
			waitingAt(4, rpImplementer, rpTester, rpImplementer, rpReviewer, rpAcceptance)},
		{"a custom implementation after the implementer, the reviewer held", "reviewing",
			"goes back to the linter's step by itself, or to reviewing" + merged, ", as the linter's step" + meantime,
			waitingAt(5, rpImplementer, rpChecker, rpCoder, rpLinter, rpReviewer)},
		{"a custom implementation held at its own place", "the coder's step",
			"goes back to the coder's step, the start it holds, by itself", "",
			waitingAt(3, rpImplementer, rpReviewer, rpCoder, rpChecker)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := goesBackWords(tc.t); got != tc.refusal {
				t.Errorf("the refusal's return words = %q, want %q", got, tc.refusal)
			}
			open := []OpenChild{{Key: "LEG-8", Status: "todo"}}
			if got, want := awaitingChildrenWords("LEG-7", tc.t, cause, open), awaitingWords(tc.held, cause, "LEG-8 (todo)", "", tc.back); got != want {
				t.Errorf("the awaiting-children notice =\n%s\nwant\n%s", got, want)
			}
		})
	}
}
