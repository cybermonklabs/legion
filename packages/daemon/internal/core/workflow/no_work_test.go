package workflow

import (
	"slices"
	"testing"
)

// noWorkIssue starts at the owner's only step, with no implementation or input work.
func noWorkIssue(attests bool) State {
	accept := LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true}
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: attests, MovedAt: 100,
		Tasks: []Task{{ID: "a", Line: []LineStep{accept}, At: 1, State: TaskRunning}},
		Runs:  []Run{{Task: "a", Place: 1, Role: Architect, Claim: owner}},
	}
}

func TestNoWorkPlanRoleFailureRetriesWithItsReport(t *testing.T) {
	t.Parallel()
	for _, stepType := range []string{TypeTesting, TypeReview} {
		t.Run(stepType, func(t *testing.T) {
			s := reviewStepTask(2)
			s.PullRequest = PullRequest{}
			s.Tasks[0].Line = s.Tasks[0].Line[1:]
			s.Tasks[0].At = 1
			s.Tasks[0].Line[0].Type = stepType
			s.Runs = s.Runs[1:]
			s.Runs[0].Place = 1
			r := auditorOn("d", VerdictFail)
			r.Summary = "The starting state failed.\nSee the failed check."

			got, effects := Step(s, NewReport(200, r))
			if d := got.Tasks[0]; d.At != 1 || d.Pass != 1 {
				t.Fatalf("the failed step left d at %d, pass %d; want a counted return to place 1", d.At, d.Pass)
			}
			pos := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectOweTask })
			want := Handoff{Role: "auditor", Head: "h2", Verdict: VerdictFail, Summary: r.Summary}
			if countKind(effects, EffectOweTask) != 1 || effects[pos].Owe.Place != 1 || effects[pos].Owe.Entry != 2 ||
				!effects[pos].Owe.MovedBack || effects[pos].Owe.Report != want {
				t.Errorf("effects = %s, want only one retry at place 1 with report %+v", encoded(effects), want)
			}
			pos = slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep })
			if countKind(effects, EffectEndStep) != 1 || effects[pos].Step.Place != 1 || effects[pos].Step.Result != ResultFailed ||
				effects[pos].Step.ReturnedTo != 1 {
				t.Errorf("effects = %s, want place 1 ended failed with a return to itself", encoded(effects))
			}
		})
	}
}

func TestInvalidReturnSpendsTheFailedReportForEachRole(t *testing.T) {
	t.Parallel()
	for _, kind := range []LineStep{
		{Phase: Testing, Role: Tester, Type: TypeTesting},
		{Phase: StepPhase, Role: "critic", Type: TypeReview},
		{Phase: Reviewing, Role: Reviewer, Type: TypeReview},
	} {
		t.Run(string(kind.Role), func(t *testing.T) {
			s := noWorkIssue(false)
			s.Tasks[0].Line = append([]LineStep{kind}, s.Tasks[0].Line...)
			s.Runs = []Run{{Task: "a", Place: 1, Role: kind.Role}}
			r := Report{Key: "bad-return", Task: "a", OwnClaim: true, Role: kind.Role,
				Serving: s.Generation, Generation: s.Generation, ReturnTo: 1, Verdict: VerdictFail}
			got, effects := Step(s, NewReport(200, r))
			if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "RETURN_REFUSED" ||
				len(got.Applied) != 1 || got.Applied[0].Key != r.Key ||
				len(got.Rows) != 0 || got.Tasks[0].At != 1 || got.Tasks[0].Pass != 0 {
				t.Fatalf("invalid return left applied=%+v, rows=%+v, task=%+v, effects=%s; want one spent refusal and no move",
					got.Applied, got.Rows, got.Tasks[0], encoded(effects))
			}
		})
	}
}

// The owner's sign-off of a task with no work ends it done at its acceptance, on a plan that
// attests and on one that does not, and moves its issue into verifying with no merge: the issue's
// own state is verifying, it stands there over the done task, and the runner is asked once to enter
// that wait (EffectVerifyUnmerged). No merger and no retro is owed, and a settle after it asks
// nothing again.
//
// The faults it catches are a task with no work left passed, waiting for an attestation no step
// gives (doneState); an issue left at done with no wait for its checks, or closed with no check
// read (verifyUnmerged); and the wait entered twice. Its control: a task that implements and whose
// line holds the retro and the merge moves into its retro at the sign-off, and its issue does not
// verify.
func TestATaskWithNoWorkEndsAtItsSignOffAndItsIssueVerifies(t *testing.T) {
	t.Parallel()
	for _, attests := range []bool{false, true} {
		signed, effects := Step(noWorkIssue(attests), NewSignOff(300, "a"))
		if a := signed.Tasks[0]; a.State != TaskDone || a.At != 1 {
			t.Fatalf("attests %t: the sign-off left a %s at %d, want it done at its acceptance, 1", attests, a.State, a.At)
		}
		if signed.OwnState != ownStateVerifying || issueStanding(signed) != Verifying {
			t.Fatalf("attests %t: the sign-off left the issue's own state %q, standing in %s; want verifying", attests, signed.OwnState, issueStanding(signed))
		}
		if n := countKind(effects, EffectVerifyUnmerged); n != 1 {
			t.Fatalf("attests %t: the sign-off answered %s, want one verify_unmerged", attests, encoded(effects))
		}
		for _, f := range effects {
			if f.Kind == EffectOweTask && (f.Owe.Role == Merger || f.Owe.Phase == Retro) {
				t.Fatalf("attests %t: the sign-off owes %s at %s, want no merger and no retro: %s", attests, f.Owe.Role, f.Owe.Phase, encoded(effects))
			}
		}
		if _, again := Step(signed, NewSettle(400)); countKind(again, EffectVerifyUnmerged) != 0 {
			t.Fatalf("attests %t: a settle of the verifying issue answered %s, want no second verify_unmerged", attests, encoded(again))
		}
	}

	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	merging := with(noWorkIssue(false), func(s *State) {
		s.Tasks[0].Line = []LineStep{impl, s.Tasks[0].Line[0], {Phase: Retro, Role: Implementer, Claim: "i"}, {Phase: Merging, Role: Merger, Claim: "m"}}
		s.Tasks[0].At = 2
		s.Runs = []Run{{Task: "a", Place: 2, Role: Architect, Claim: owner}}
	})
	signed, effects := Step(merging, NewSignOff(300, "a"))
	if a := signed.Tasks[0]; a.At != 3 || signed.OwnState != "" || countKind(effects, EffectVerifyUnmerged) != 0 {
		t.Fatalf("control: the sign-off of a task that merges left it at %d with the issue's own state %q and answered %s, "+
			"want it at its retro, 3, and no verifying", a.At, signed.OwnState, encoded(effects))
	}
}

func TestACompletedPlanOfNoWorkNeedsVerifies(t *testing.T) {
	t.Parallel()
	s := noWorkIssue(false)
	s.Runs = nil
	s.Tasks[0].State = TaskDone
	b := s.Tasks[0]
	b.ID, b.Needs = "b", []string{"a"}
	s.Tasks = append(s.Tasks, b)
	next, effects := Step(s, NewSettle(300))
	if next.OwnState != ownStateVerifying || countKind(effects, EffectVerifyUnmerged) != 1 {
		t.Fatalf("completed no-work tasks left issue in %q and answered %s, want one verifying move",
			next.OwnState, encoded(effects))
	}
}

// A join reads nothing of a need with no work once that need passed: b, which implements and
// needs a, the owner's acceptance alone, joins no head of a, so its join is ready with no input of a.
// Before a's sign-off the join waits for a, as for any need. The fault it catches is a join that
// waits for ever for the head of a need that has none. Its control: a need that implements, passed
// at its head, is one input of the join at that head.
func TestAJoinReadsNothingOfANeedWithNoWork(t *testing.T) {
	t.Parallel()
	accept := LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true}
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	a := Task{ID: "a", Line: []LineStep{accept}, At: 1, State: TaskRunning}
	b := Task{ID: "b", Line: []LineStep{impl}, Needs: []string{"a"}}
	if _, ready := joinInputs([]Task{a, b}, b); ready {
		t.Fatalf("b's join is ready before its need a passed, want it waiting for a")
	}
	a.State = TaskDone
	if inputs, ready := joinInputs([]Task{a, b}, b); !ready || len(inputs) != 0 {
		t.Fatalf("b's join once a is done = %+v (ready %t), want it ready with no input", inputs, ready)
	}
	worked := Task{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "a1"}
	if inputs, ready := joinInputs([]Task{worked, b}, b); !ready || !slices.Equal(inputs, []Input{{Key: "a", Head: "a1"}}) {
		t.Fatalf("control: b's join of a need that implements = %+v (ready %t), want a at a1", inputs, ready)
	}
}

// countKind is how many of effects are of kind.
func countKind(effects []Effect, kind EffectKind) int {
	n := 0
	for _, f := range effects {
		if f.Kind == kind {
			n++
		}
	}
	return n
}
