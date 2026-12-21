package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The move back, the retry and the lost worker, each on a state of the copy's witnesses (Proofs.lean's
// Witness.at_: task a on the line planner, implementer, tester, reviewer, retro, merger), matched to
// the engine test whose behaviour it keeps, with the engine's words. The copy's S6Cases.lean states
// the same cases.

func s6Line() []LineStep {
	return []LineStep{
		{Phase: Planning, Role: Planner, Claim: "p"},
		{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true},
		{Phase: Testing, Role: Tester, Claim: "t"},
		{Phase: Reviewing, Role: Reviewer, Claim: "v"},
		{Phase: Retro, Role: Implementer, Claim: "i"},
		{Phase: Merging, Role: Merger, Claim: "m"},
	}
}

func s6Run(place int64, role, claim string, entry int64) Run {
	return Run{Task: "a", Place: place, Role: role, Claim: claim, Entry: entry, Given: true}
}

// s6At is task a running at place, each step before it and its own entered once; its pull request
// open at h2, GitHub's merge state of it clean.
func s6At(place int64) State {
	runs := []Run{s6Run(1, Planner, "p", 1), s6Run(2, Implementer, "i", 1), s6Run(3, Tester, "t", 1), s6Run(4, Reviewer, "v", 1),
		s6Run(5, Implementer, "i", 2), s6Run(6, Merger, "m", 1)}
	return State{Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect",
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2", MergeState: "clean"},
		Tasks:       []Task{{ID: "a", Line: s6Line(), At: place, State: TaskRunning}},
		Runs:        runs[:min(int(place), len(runs))]}
}

func testerBack() Backward {
	return Backward{Task: "a", Role: Tester, To: Implementing, Reason: "the head fails", By: "t", Entry: 1}
}

func backAt(s State, b Backward) (State, []Effect) { return Step(s, NewBackward(200, b)) }

func kinds(effects []Effect) []EffectKind {
	out := make([]EffectKind, len(effects))
	for i, e := range effects {
		out[i] = e.Kind
	}
	return out
}

func refusalWords(effects []Effect) []string {
	var out []string
	for _, e := range effects {
		out = append(out, e.Refuse.Words)
	}
	return out
}

func refusalCodes(effects []Effect) []string {
	var out []string
	for _, e := range effects {
		out = append(out, e.Refuse.Code)
	}
	return out
}

// No move back changes a task whose work is on main (engine_test.go's
// TestABackwardMoveOfAMergedIssueIsRefused).
func TestStepBackwardOfWorkOnMainIsRefused(t *testing.T) {
	t.Parallel()
	merged := s6At(3)
	merged.Tasks[0].PullState = PullRequestMerged
	next, effects := backAt(merged, testerBack())
	if got := refusalCodes(effects); !slices.Equal(got, []string{"BACKWARD_REFUSED"}) {
		t.Fatalf("the move back of work on main answered %v, want one BACKWARD_REFUSED", got)
	}
	if got, want := refusalWords(effects), []string{backwardMergedWords(Tester, "L-7", Implementing)}; !slices.Equal(got, want) {
		t.Errorf("the refusal says %q, want %q", got, want)
	}
	if !reflect.DeepEqual(next.Tasks, merged.Tasks) {
		t.Errorf("the refused move back left the tasks %+v, want them unchanged", next.Tasks)
	}
}

// The onMain guard refuses to move a task whose passed head is already on main
// (PassedHeadOnMain), even if its own pull request is still open. The task stays where it was.
// A guard that checks only the task's pull request moves it back to implementing and raises its
// return count (Step.lean's backwardGuard and the planted fault S6OnMainMovesBack.ownPullOnly).
func TestStepBackwardOfWorkOnMainByItsPassedHeadIsRefused(t *testing.T) {
	t.Parallel()
	onMain := s6At(3)
	onMain.Tasks[0].PassedHead, onMain.Tasks[0].PassedHeadOnMain = "h2", true
	onMain.Tasks[0].PullState = PullRequestOpen
	next, effects := backAt(onMain, testerBack())
	if got := refusalCodes(effects); !slices.Equal(got, []string{"BACKWARD_REFUSED"}) {
		t.Fatalf("the move back of a task whose passed head is on main answered %v (effects %v), want one BACKWARD_REFUSED", got, kinds(effects))
	}
	if got, want := refusalWords(effects), []string{backwardMergedWords(Tester, "L-7", Implementing)}; !slices.Equal(got, want) {
		t.Errorf("the refusal says %q, want %q", got, want)
	}
	if !reflect.DeepEqual(next.Tasks, onMain.Tasks) {
		t.Errorf("the refused move back left the tasks %+v, want them unchanged", next.Tasks)
	}
}

// The tester's move back returns the task to implementing, counts one return, tells the owner
// why, ends the tester's run as failed and returned, and posts the reason
// (engine_test.go's TestABackwardMovesNoticeNamesTheMoveAndItsReason, backward_reason_test.go's
// TestABackwardMoveThatKeepsItsStatusPostsItsReasonAsAMessage).
func TestStepBackwardOfTheTesterMovesTheTaskBack(t *testing.T) {
	t.Parallel()
	next, effects := backAt(s6At(3), testerBack())
	if got, want := kinds(effects), []EffectKind{EffectOweTask, EffectOpen, EffectNotice, EffectEndStep, EffectPost}; !slices.Equal(got, want) {
		t.Fatalf("the move back emitted %v, want %v", got, want)
	}
	if a := next.Tasks[0]; a.At != 2 || a.Pass != 1 {
		t.Errorf("task a stands at %d with Pass %d, want 2 and 1", a.At, a.Pass)
	}
	if !effects[0].Owe.MovedBack {
		t.Error("the implementer's task is not owed moved back")
	}
	if got, want := effects[2].Notice.Why, backwardNoticeWords(Implementing, Tester, "the head fails"); got != want {
		t.Errorf("the notice says %q, want %q", got, want)
	}
	if step := effects[3].Step; step.Result != ResultFailed || step.ReturnedTo != 2 {
		t.Errorf("the tester's run ended %+v, want failed and returned to 2", step)
	}
	if got, want := effects[4].Message.Body, "Legion moved this issue from testing back to implementing at the tester's request: the head fails."; got != want {
		t.Errorf("the post says %q, want %q", got, want)
	}
}

func TestStepBackwardRefusals(t *testing.T) {
	t.Parallel()
	reentered := s6At(3)
	reentered.Runs = append(slices.Clone(reentered.Runs), s6Run(3, Tester, "t", 2))
	reviewer := testerBack()
	reviewer.Role, reviewer.By = Reviewer, "v"
	toReviewing := testerBack()
	toReviewing.To = Reviewing
	wrongPhase := testerBack()
	wrongPhase.ReturnTo = 1
	notBefore := testerBack()
	notBefore.ReturnTo, notBefore.To = 3, Testing
	staleGeneration := testerBack()
	staleGeneration.Role, staleGeneration.Generation = Architect, 2
	for _, c := range []struct {
		name string
		s    State
		b    Backward
		code string
		word string
	}{
		// backward_entry_test.go's TestAMoveBackOfAnEntryRaisedSinceMovesNothing.
		{"an entry behind the one the phase stands on", reentered, testerBack(), "BACKWARD_REFUSED", backwardStaleWords("L-7", Tester, Testing, 2, 1)},
		// accepting_test.go's TestAPlannersBackwardMoveFromAcceptingIsRefused.
		{"a role that does not run the step", s6At(3), reviewer, "BACKWARD_REFUSED",
			backwardNotTheRoleWords(Testing, "L-7", "the tester's", Reviewer, Implementing)},
		// engine_test.go's TestABackwardMoveNoRowServesIsRefused.
		{"no earlier place runs as the phase named", s6At(3), toReviewing, "BACKWARD_REFUSED",
			backwardUnservedWords(Testing, Reviewing, Tester, "L-7")},
		// deployment_step_test.go's TestABackwardMoveNamesItsPlaceWithReturnTo.
		{"returnTo names a step of another phase", s6At(3), wrongPhase, "BACKWARD_REFUSED",
			backwardReturnPhaseWords(1, 1, Planner, "a", Planning, Implementing)},
		{"returnTo names a step not before the one that moves back", s6At(3), notBefore, "BACKWARD_REFUSED",
			backwardReturnNotBeforeWords(3, Tester, "a", "L-7", "step 3 (tester)")},
		// awaiting_children_test.go: the architect's move back is fenced on the generation its route read.
		{"the architect's move of another generation", s6At(3), staleGeneration, "BACKWARD_STALE_GENERATION",
			backwardStaleGenerationWords("L-7", 2, 3)},
	} {
		t.Run(c.name, func(t *testing.T) {
			next, effects := backAt(c.s, c.b)
			if got := refusalCodes(effects); !slices.Equal(got, []string{c.code}) {
				t.Fatalf("the move back answered %v, want one %s", got, c.code)
			}
			if got := effects[0].Refuse.Words; got != c.word {
				t.Errorf("the refusal says %q, want %q", got, c.word)
			}
			want := c.s
			want.LastEffect++
			if !reflect.DeepEqual(next, want) {
				t.Errorf("the refused move back changed the state:\n%s\nwant only the effect counter raised", encoded(next))
			}
		})
	}
}

// deployment_step_test.go's TestABackwardMoveNamesItsPlaceWithReturnTo: returnTo names the place.
func TestStepBackwardWithReturnToMovesToThatPlace(t *testing.T) {
	t.Parallel()
	b := testerBack()
	b.To, b.ReturnTo = Planning, 1
	if next, _ := backAt(s6At(3), b); next.Tasks[0].At != 1 {
		t.Errorf("the move back with returnTo 1 left task a at %d, want 1", next.Tasks[0].At)
	}
}

// deployment_step_test.go's TestAMoveBackFromTheRetroOrTheMergeNamesItsStepWithReturnTo: the merger's
// move back out of the merge carries the open defects first, and ends no retro beside the merge.
func TestStepBackwardOutOfTheMergeCarriesTheDefectsFirst(t *testing.T) {
	t.Parallel()
	b := testerBack()
	b.Role, b.By = Merger, "m"
	_, effects := backAt(s6At(6), b)
	if got, want := kinds(effects), []EffectKind{EffectCarryDefects, EffectOweTask, EffectOpen, EffectNotice, EffectEndStep, EffectPost}; !slices.Equal(got, want) {
		t.Fatalf("the merger's move back emitted %v, want %v", got, want)
	}
	if got := effects[0].Step; got.Task != "a" || got.Place != 6 || got.Role != Merger {
		t.Errorf("carry_defects names %+v, want task a's merge, place 6, the merger", got)
	}
}

// ownerLine is the steps of deployment_step_test.go's TestABackwardMoveNamesItsPlaceWithReturnTo,
// `implementer checker linter acceptance:owner`, each role the deployment defines a step that runs
// as step, with the checker's step keyed k where keyed: `implementer checker:k linter
// acceptance:owner` (the copy's S6Cases.ownerLine).
func ownerLine(keyed bool) []LineStep {
	checker := LineStep{Phase: StepPhase, Role: "checker", Claim: "c"}
	if keyed {
		checker.Key = "k"
	}
	return []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true},
		checker,
		{Phase: StepPhase, Role: "linter", Claim: "l"},
		{Phase: Accepting, Role: Architect, Claim: "L-1/architect", Type: "acceptance", Owner: true, Key: "owner"},
	}
}

// ownerAt is task a of ownerLine(keyed) running at place, its owner's acceptance at place 4.
func ownerAt(keyed bool, place int64) State {
	s := s6At(4)
	s.Tasks, s.Runs = []Task{{ID: "a", Line: ownerLine(keyed), At: place, State: TaskRunning}}, nil
	return s
}

func ownerBack(to Phase, n int64) Backward {
	return Backward{Role: Architect, To: to, ReturnTo: n, Reason: "the check missed a case"}
}

// The engine's refusals of a move back name a step by its plan's word (record.PlanStep.Role,
// stepWord): the owner's acceptance, whose line role is its architect, is `acceptance`. At the
// owner's acceptance of `implementer checker linter acceptance:owner`, the owner's move to step with
// returnTo 2 goes to the checker's step and with returnTo 3 to the linter's; a to that is not the
// phase the named step runs as is refused, and so is returnTo 4, the step that moves back, each in
// the engine's words; a refused move moves no task (the copy's S6Cases.owner_names_acceptance).
func TestStepBackwardNamesTheOwnersStepAcceptance(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n  int64
		to Phase
		at int64
	}{{2, StepPhase, 2}, {3, StepPhase, 3}} {
		if next, _ := backAt(ownerAt(false, 4), ownerBack(c.to, c.n)); next.Tasks[0].At != c.at {
			t.Errorf("the owner's move back to step with returnTo %d left task a at %d, want %d", c.n, next.Tasks[0].At, c.at)
		}
	}
	for _, c := range []struct {
		to   Phase
		n    int64
		want string
	}{
		{Implementing, 2, "returnTo 2 names step 2 (checker) of task a, which runs as step, and to names implementing; this move changed nothing."},
		{StepPhase, 4, "returnTo is 4, and step 4 (acceptance) of task a of L-7 is not before step 4 (acceptance), the step that moves " +
			"back; send the move again naming an earlier step, or without returnTo; nothing was recorded"},
	} {
		next, effects := backAt(ownerAt(false, 4), ownerBack(c.to, c.n))
		if got := refusalWords(effects); !slices.Equal(got, []string{c.want}) {
			t.Errorf("the owner's move to %s with returnTo %d is refused %q, want %q", c.to, c.n, got, c.want)
		}
		if !reflect.DeepEqual(next.Tasks, ownerAt(false, 4).Tasks) {
			t.Errorf("the refused move to %s with returnTo %d moved task a to %d", c.to, c.n, next.Tasks[0].At)
		}
	}
}

// Retrying a step with no recorded run creates a new entry, owes its start, and emits open.
// The start is fresh if requested (api's TestAPlainRetryWhoseStartWaitsForASlotNamesTheWait).
// Refusing with PHASE_NOT_RESTARTED would leave such a step unable to start.
func TestStepRetryOfAStepNoRunEnteredOwesItsStart(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		s := s6At(3)
		s.Runs = s.Runs[:2]
		next, effects := retryAt(s, Retry{Role: Tester, Claim: "t", Reason: "again", Fresh: fresh})
		if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectOweTask, EffectOpen}) {
			t.Fatalf("the retry of a step no run entered (fresh %t) emitted %v, want owe_task and open", fresh, got)
		}
		if o := effects[0].Owe; o.Entry != 1 || o.Fresh != fresh || o.Role != Tester || o.Place != 3 {
			t.Errorf("the retry owes %+v, want the tester's step 3 at a new entry 1, fresh %t", o, fresh)
		}
		if run, ok := entryRun(next.Runs, "a", 3, Tester); !ok || run.Entry != 1 {
			t.Errorf("the tester's run after the retry = %+v (%t), want entry 1 entered", run, ok)
		}
	}
}

// The list of a task's steps writes each step as its plan does, role:key where the step has a key
// and the role alone where it has none (plan.Words): task a, standing at place 5, past its line, is
// refused a move that names a step, in a list that writes the checker's key k where the plan keys
// it and the owner's key always; a refusal that names one step names it by its plan's word alone,
// `checker`, with no key (the copy's S6Cases.keyed_steps_listed).
func TestStepBackwardListsTheStepsAsThePlanWritesThem(t *testing.T) {
	t.Parallel()
	list := func(checker string) string {
		return "returnTo is 1, and task a of L-7 has no step that runs as admitted now (its steps are implementer " + checker +
			" linter acceptance:owner), so this move names no step of the task to return to; send the move again without returnTo; nothing was recorded"
	}
	for _, c := range []struct {
		name  string
		keyed bool
		at    int64
		to    Phase
		n     int64
		want  string
	}{
		{"the keyed checker listed with its key", true, 5, Implementing, 1, list("checker:k")},
		{"the unkeyed checker listed by its role", false, 5, Implementing, 1, list("checker")},
		{"one step named by its word, no key", true, 4, Implementing, 2,
			"returnTo 2 names step 2 (checker) of task a, which runs as step, and to names implementing; this move changed nothing."},
	} {
		if _, effects := backAt(ownerAt(c.keyed, c.at), ownerBack(c.to, c.n)); !slices.Equal(refusalWords(effects), []string{c.want}) {
			t.Errorf("%s: the refusal says %q, want %q", c.name, refusalWords(effects), c.want)
		}
	}
}

// A failed report checks the return place with the same wording as a move back. The refusal
// names one step as "step N (word)", including "acceptance" for the owner's step, and lists
// the task's steps as the plan writes them, including keys as role:key.
func TestTheReportsFailNamesEachStepAsItsPlanDoes(t *testing.T) {
	t.Parallel()
	past := Task{ID: "a", Line: ownerLine(true), At: 5, State: TaskRunning}
	if got, want := returnRefusal("L-7", past, 0, Testing, 1),
		"returnTo is 1, and task a of L-7 has no step that runs as testing now (its steps are implementer checker:k linter acceptance:owner), "+
			"so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing"; got != want {
		t.Errorf("the fail at no step is refused %q, want %q", got, want)
	}
	line := append(ownerLine(false), LineStep{Phase: Testing, Role: Tester, Claim: "t"})
	atTester := Task{ID: "a", Line: line, At: 5, State: TaskRunning}
	if got, want := returnRefusal("L-7", atTester, 4, Testing, 4),
		"returnTo is 4, and step 4 (acceptance) of task a of L-7 is not before step 4 (acceptance), the step that failed; "+
			"send the fail again naming an earlier step, or without returnTo; this report moved nothing"; got != want {
		t.Errorf("the fail naming the owner's step from it is refused %q, want %q", got, want)
	}
}

func testerRetry() Retry { return Retry{Role: Tester, Claim: "t", Reason: "again"} }

func retryAt(s State, r Retry) (State, []Effect) { return Step(s, NewRetry(200, r)) }

// A retry of a step that can run owes its existing entry again, with a fresh session if requested.
// If the core already owes the entry, it resends it without a second open effect
// (entry_test.go's TestAHeldPhasesRetryRaisesNoEntry).
func TestStepRetryOwesTheEntryAgain(t *testing.T) {
	t.Parallel()
	fresh := testerRetry()
	fresh.Fresh = true
	next, effects := retryAt(s6At(3), fresh)
	if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectOweEntry, EffectOpen}) {
		t.Fatalf("the retry emitted %v, want owe_entry and open", got)
	}
	if o := effects[0].Owe; o.Entry != 1 || !o.Fresh {
		t.Errorf("the retry owes %+v, want entry 1 again, fresh", o)
	}
	if !reflect.DeepEqual(next.Runs, s6At(3).Runs) {
		t.Errorf("the retry changed the runs to %+v, want no entry raised", next.Runs)
	}
	owed := s6At(3)
	owed.Owed = []Owed{{Effect: 5, Claim: "t", Task: "a", Place: 3, Role: Tester, Entry: 1}}
	if _, effects := retryAt(owed, testerRetry()); len(effects) != 1 || effects[0].Kind != EffectOweEntry || !effects[0].Owe.Resent {
		t.Errorf("the retry of an owed entry emitted %v, want one owe_entry re-sent", kinds(effects))
	}
}

func TestHeldJoinedReviewerRecoveryKeepsTesterStart(t *testing.T) {
	t.Parallel()

	const testerEntry, reviewerEntry = 7, 11
	tester := Owed{Effect: 5, Claim: "t", Task: "a", Place: 3, Role: Tester, Entry: testerEntry}
	fixture := func() State {
		s := s6At(3)
		s.Tasks[0].Line[3].Together = true
		s.Runs[2].Entry, s.Runs[2].Phase = testerEntry, Testing
		s.Runs = append(s.Runs, Run{Task: "a", Place: 4, Role: Reviewer, Claim: "v", Entry: reviewerEntry, Phase: Reviewing, Given: true})
		s.Rows = []Row{
			{Task: "a", Place: 3, Role: Tester, Claim: "t"},
			{Task: "a", Place: 4, Role: Reviewer, Claim: "v"},
		}
		s.Owed, s.LastEffect = []Owed{tester}, 6
		s.LostWorkers = []LostWorker{{Claim: "v", Task: "a", Place: 4, Entry: reviewerEntry, N: 1, At: 100}}
		return s
	}
	reviewer := Retry{Task: "a", Role: Reviewer, Claim: "v", Generation: 3, Place: 4, Entry: reviewerEntry}

	t.Run("tester_retry_control", func(t *testing.T) {
		next, effects := Step(fixture(), NewRetry(200, Retry{Task: "a", Role: Tester, Claim: "t"}))
		if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectOweEntry}) {
			t.Fatalf("ordinary tester retry emitted %v: want one resend, with no new obligation", got)
		}
		if o := effects[0].Owe; o.Task != "a" || o.Place != 3 || o.Role != Tester || o.Claim != "t" || o.Entry != testerEntry || !o.Resent {
			t.Errorf("ordinary tester retry emitted %+v: want a resend of the tester's saved entry %d at step 3", o, testerEntry)
		}
		want := fixture()
		want.LastEffect = next.LastEffect
		if !reflect.DeepEqual(next, want) {
			t.Errorf("ordinary tester retry changed the saved state:\n%s\nwant:\n%s", encoded(next), encoded(want))
		}
	})

	for _, tc := range []struct {
		name   string
		change func(*State, *Retry)
	}{
		{"old_generation", func(_ *State, r *Retry) { r.Generation-- }},
		{"missing_task", func(_ *State, r *Retry) { r.Task = "left" }},
		{"different_place", func(_ *State, r *Retry) { r.Place = 3 }},
		{"not_joined", func(s *State, _ *Retry) { s.Tasks[0].Line[3].Together = false }},
		{"superseded_claim", func(_ *State, r *Retry) { r.Claim = "v-old" }},
		{"superseded_entry", func(s *State, _ *Retry) { s.Runs[3].Entry++ }},
		{"newer_obligation_without_run", func(s *State, _ *Retry) {
			s.Owed = append(s.Owed, Owed{Effect: 7, Claim: "v", Task: "a", Place: 4, Role: Reviewer, Entry: reviewerEntry + 1})
			s.LastEffect = 8
		}},
		{"report_taken", func(s *State, _ *Retry) { s.Tasks[0].GroupTaken = []int64{4} }},
		{"completed_reviewer", func(s *State, _ *Retry) {
			s.Rows[1].Completed, s.Rows[1].Commit = 150, "h2"
			s.Rows[1].Decision = ReviewDecision{State: DecisionApproved, Head: "h2"}
		}},
		{"still_waiting_member", func(s *State, _ *Retry) {
			s.Tasks[0].Line[2].Agent, s.Tasks[0].Line[3].Agent = "shared", "shared"
			s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "a", Place: 4, Role: Reviewer, Claim: "v", Agent: "shared", ClaimAgent: "v",
				Since: 150, Episode: 7, Start: Owe{Claim: "v", Role: Reviewer, Task: "a", Place: 4, Phase: Reviewing}}}
			s.LastEffect = 8
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, r := fixture(), reviewer
			tc.change(&s, &r)
			before := encoded(s)
			next, effects := Step(s, NewRetry(200, r))
			if got := refusalCodes(effects); !slices.Equal(got, []string{"PHASE_NOT_RESTARTED"}) {
				t.Errorf("ineligible retry emitted %v with refusals %v: want only PHASE_NOT_RESTARTED", kinds(effects), got)
			}
			next.LastEffect = s.LastEffect
			if got := encoded(next); got != before {
				t.Errorf("ineligible reviewer retry changed the saved state:\n%s\nwant:\n%s", got, before)
			}
		})
	}

	t.Run("matching_reviewer", func(t *testing.T) {
		next, effects := Step(fixture(), NewRetry(200, reviewer))
		if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectOweEntry, EffectOpen}) {
			t.Fatalf("saved reviewer retry emitted %v (refusal codes %v): want owe_entry and open for the reviewer only", got, refusalCodes(effects))
		}
		owe, open := effects[0], effects[1].Open
		if o := owe.Owe; o.Task != "a" || o.Place != 4 || o.Phase != Reviewing || o.Role != Reviewer || o.Claim != "v" || o.Entry != reviewerEntry || o.Resent {
			t.Errorf("saved reviewer retry owes %+v: want a new obligation for the reviewer's existing entry %d at step 4", o, reviewerEntry)
		}
		if open.Kind != ObligationStep || open.Subject != "L-7/a/4/reviewer/11" || open.Episode != int64(owe.ID) || owe.ID == tester.Effect {
			t.Errorf("saved reviewer retry opens %+v: want a distinct step obligation for L-7/a/4/reviewer/11 at effect %d", open, owe.ID)
		}
		want := fixture()
		want.LastEffect = next.LastEffect
		want.Owed = append(want.Owed, Owed{Effect: owe.ID, Claim: "v", Task: "a", Place: 4, Role: Reviewer, Entry: reviewerEntry})
		if !reflect.DeepEqual(next, want) {
			t.Errorf("saved reviewer retry changed more than the reviewer's obligation:\n%s\nwant:\n%s", encoded(next), encoded(want))
		}

		again, effects := Step(next, NewRetry(201, reviewer))
		if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectOweEntry}) {
			t.Fatalf("retry of the owed reviewer emitted %v: want one resend, with no new obligation", got)
		}
		if o := effects[0].Owe; o.Task != "a" || o.Place != 4 || o.Role != Reviewer || o.Claim != "v" || o.Entry != reviewerEntry || !o.Resent {
			t.Errorf("retry of the owed reviewer emitted %+v: want a resend of step 4 entry %d", o, reviewerEntry)
		}
		want.LastEffect = again.LastEffect
		if !reflect.DeepEqual(again, want) {
			t.Errorf("retry of the owed reviewer changed its obligation or sibling:\n%s\nwant:\n%s", encoded(again), encoded(want))
		}
	})
}

func TestStepRetryRefusals(t *testing.T) {
	t.Parallel()
	other := testerRetry()
	other.Claim = "u"
	lingering := s6At(3)
	lingering.Lingers = true
	for _, c := range []struct {
		name string
		s    State
		r    Retry
		code string
	}{
		// claims_of_a_task_test.go: a retry asked of a claim that no longer works the step.
		{"another claim works the step", s6At(3), other, "PHASE_NOT_RESTARTED"},
		// hold_test.go's TestARestartInALingeringTreeChangesNothing.
		{"a lingering tree", lingering, testerRetry(), "TREE_LINGERING"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, effects := retryAt(c.s, c.r); !slices.Equal(refusalCodes(effects), []string{c.code}) {
				t.Errorf("the retry answered %v, want one %s", refusalCodes(effects), c.code)
			}
		})
	}
	if _, effects := retryAt(s6At(3), other); !slices.Equal(refusalWords(effects), []string{stepMovedWords(Tester, "L-7", "t", "u")}) {
		t.Errorf("the refusal of another claim says %q", refusalWords(effects))
	}
}

func TestRetryDoesNotBypassATerminalChildInputWait(t *testing.T) {
	t.Parallel()
	for _, target := range []Phase{Retro, Merging} {
		t.Run(string(target), func(t *testing.T) {
			s := s6At(4)
			place := slices.IndexFunc(s.Tasks[0].Line, func(step LineStep) bool { return step.Phase == target })
			if place < 0 {
				t.Fatalf("test line has no %s place", target)
			}
			s.Tasks[0].At, s.Tasks[0].State = int64(place+1), TaskAwaitingChildren
			s.ChildrenWait = ChildrenWait{Owner: s.Tasks[0].ID, Start: target, Since: 200, Children: []string{"L-9"}}
			role := s.Tasks[0].Line[place].Role
			next, effects := retryAt(s, Retry{Task: s.Tasks[0].ID, Role: role, Reason: "again"})
			if next.Tasks[0].At != int64(place+1) || next.Tasks[0].State != TaskAwaitingChildren ||
				next.ChildrenWait.Owner != s.ChildrenWait.Owner || next.ChildrenWait.Start != target ||
				len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "PHASE_NOT_RESTARTED" {
				t.Fatalf("retry must leave the task's %s input wait intact and start nothing: task %+v, wait %+v, effects %+v",
					target, next.Tasks[0], next.ChildrenWait, effects)
			}
		})
	}
}

// heldA is task a holding its implementer start for its busy agent: the start the engine hands the
// core, on a claim another task's step runs under (the copy's StartHandedOff.busy_waits).
func heldA(t *testing.T) State {
	t.Helper()
	busy := s6At(2)
	busy.RunningAgentsKnown = true
	busy.RunningAgents = []AgentOccupant{{Task: "z", Place: 1, ClaimAgent: "i"}}
	held, _ := Step(busy, NewAwaitAgent(300, Owe{Claim: "i", Role: Implementer, Task: "a", Place: 2, Phase: Implementing}))
	if held.Tasks[0].Wait != WaitAgent {
		t.Fatalf("task a waits %q after the hand-off, want its agent: this case proves nothing", held.Tasks[0].Wait)
	}
	return held
}

// A fresh retry ends the earlier wait and emits one await_agent with a fresh start and one open.
// The start stays held. A plain retry or another fresh retry of that fresh, held start changes
// nothing.
func TestStepRetryOfAHeldStartKeepsItHeld(t *testing.T) {
	t.Parallel()
	held := heldA(t)
	fresh := Retry{Role: Implementer, Claim: "i", Reason: "again", Fresh: true}
	next, effects := retryAt(held, fresh)
	type kindFresh struct {
		kind  EffectKind
		fresh bool
	}
	var got []kindFresh
	for _, e := range effects {
		got = append(got, kindFresh{e.Kind, e.Owe.Fresh})
	}
	if want := []kindFresh{{EffectMoot, false}, {EffectAwaitAgent, true}, {EffectOpen, false}}; !slices.Equal(got, want) {
		t.Fatalf("the fresh retry of a held start emitted %v, want %v", got, want)
	}
	if len(next.AgentWaiters) != 1 || !next.AgentWaiters[0].Start.Fresh {
		t.Errorf("the waiters after the fresh retry are %+v, want one, held fresh", next.AgentWaiters)
	}
	plain := fresh
	plain.Fresh = false
	if again, effects := retryAt(held, plain); len(effects) != 0 || !reflect.DeepEqual(again, held) {
		t.Errorf("a plain retry of a held start emitted %v, want nothing changed", kinds(effects))
	}
	if again, effects := retryAt(next, fresh); len(effects) != 0 || !reflect.DeepEqual(again, next) {
		t.Errorf("a fresh retry of a start held fresh emitted %v, want nothing changed", kinds(effects))
	}
}

// A start held fresh is owed fresh when its agent comes free.
func TestStepAFreshHeldStartIsOwedFresh(t *testing.T) {
	t.Parallel()
	held, _ := retryAt(heldA(t), Retry{Role: Implementer, Claim: "i", Reason: "again", Fresh: true})
	held.RunningAgents = nil
	_, effects := Step(held, NewAgentAvailable(400, held.Generation))
	i := slices.IndexFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask })
	if i < 0 || !effects[i].Owe.Fresh {
		t.Fatalf("the release of a start held fresh emitted %v, want an owe_task, fresh", kinds(effects))
	}
}

// If the tester's session ends after delivery, the core owes the same entry and emits an open
// effect owned by the issue's owner. If the core already owes the entry or the claim does not work
// a step of the named role, nothing changes.
func TestStepWorkerLostOwesTheEntryAgain(t *testing.T) {
	t.Parallel()
	lost := WorkerLost{Claim: "t", Role: Tester}
	_, effects := Step(s6At(3), NewWorkerLost(200, lost))
	if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectOweEntry, EffectOpen}) {
		t.Fatalf("the lost worker emitted %v, want owe_entry and open", got)
	}
	if effects[0].Owe.Entry != 1 || effects[1].Open.Owner != "L-1/architect" {
		t.Errorf("the lost worker owes entry %d, open owned by %q; want entry 1, the issue's owner", effects[0].Owe.Entry, effects[1].Open.Owner)
	}
	owed := s6At(3)
	owed.Owed = []Owed{{Effect: 5, Claim: "t", Task: "a", Place: 3, Role: Tester, Entry: 1}}
	if next, effects := Step(owed, NewWorkerLost(200, lost)); len(effects) != 0 || !reflect.DeepEqual(next, owed) {
		t.Errorf("a lost worker whose entry is owed emitted %v, want nothing", kinds(effects))
	}
	if next, effects := Step(s6At(3), NewWorkerLost(200, WorkerLost{Claim: "t", Role: Reviewer})); len(effects) != 0 || !reflect.DeepEqual(next, s6At(3)) {
		t.Errorf("a lost worker of another role emitted %v, want nothing", kinds(effects))
	}
}

// The restart of a lost worker is bounded: where Limit of the points the core keeps of that claim's
// run, this end counted, fall at that run, whenever each fell, the entry is not owed again and the
// issue's architect is told that the restarts stopped; the end is kept as a point either way. The
// count has no time window. A different place or a new entry at the same place counts from zero.
func TestStepWorkerLostStopsAtItsLimit(t *testing.T) {
	t.Parallel()
	const hour core.Time = 60 * 60 * 1000
	at := 5 * hour
	lost := WorkerLost{Claim: "t", Role: Tester, Limit: 3}
	point := func(n int64, place int64, ago core.Time) LostWorker {
		return LostWorker{Claim: "t", Task: "a", Place: place, Entry: 1, At: at - ago, N: n}
	}
	for _, c := range []struct {
		name    string
		earlier []LostWorker
	}{
		{name: "the third end a second after the others", earlier: []LostWorker{point(1, 3, 2000), point(2, 3, 1000)}},
		{name: "the third end hours after the others", earlier: []LostWorker{point(1, 3, 3*hour), point(2, 3, hour+1000)}},
	} {
		twice := s6At(3)
		twice.LostWorkers = c.earlier
		next, effects := Step(twice, NewWorkerLost(at, lost))
		if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectNotice}) || effects[0].Notice.Kind != NoticeRestartsStopped ||
			effects[0].Notice.To != "L-1/architect" || effects[0].Notice.Task != "a" || effects[0].Notice.Place != 3 {
			t.Fatalf("%s emitted %v (%+v), want the architect's worker-restarts-stopped notice of task a at 3 alone", c.name, got, effects)
		}
		if want := append(slices.Clone(twice.LostWorkers), point(3, 3, 0)); !reflect.DeepEqual(next.LostWorkers, want) {
			t.Errorf("%s kept %+v, want %+v", c.name, next.LostWorkers, want)
		}
	}
	for _, c := range []struct {
		name     string
		oldPlace int64
		entry    int64
	}{
		{name: "another step", oldPlace: 2, entry: 1},
		{name: "a new entry at the same step", oldPlace: 3, entry: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := s6At(3)
			s.Runs[2] = s6Run(3, Tester, "t", c.entry)
			s.LostWorkers = []LostWorker{point(1, c.oldPlace, 2000), point(2, c.oldPlace, 1000)}
			next, effects := Step(s, NewWorkerLost(at, lost))
			if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectOweEntry, EffectOpen}) || effects[0].Owe.Entry != c.entry {
				t.Fatalf("emitted %v (%+v), want owe_entry and open for entry %d", got, effects, c.entry)
			}
			added := point(1, 3, 0)
			added.Entry = c.entry
			if want := append(slices.Clone(s.LostWorkers), added); !reflect.DeepEqual(next.LostWorkers, want) {
				t.Errorf("kept %+v, want %+v", next.LostWorkers, want)
			}
		})
	}
}

// At S6's per-run loss limit the step stays open and is owed no more automatically: the
// architect is told, in worker-restarts-stopped, to find the cause and escalate, and the
// controller's ordinary claims retry owes the same entry once, raising no entry and keeping the
// count. So a later loss of that run, after the retried start was delivered, is still at the limit.
func TestLossLimitKeepsNormalEscalationAndClaimRetry(t *testing.T) {
	t.Parallel()
	const at core.Time = 5 * 60 * 60 * 1000
	lost := WorkerLost{Claim: "t", Role: Tester, Limit: 3}
	start := s6At(3)
	start.LostWorkers = []LostWorker{
		{Claim: "t", Task: "a", Place: 3, Entry: 1, At: at - 2000, N: 1},
		{Claim: "t", Task: "a", Place: 3, Entry: 1, At: at - 1000, N: 2},
	}
	requireStopped := func(what string, s State, effects []Effect) {
		t.Helper()
		if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectNotice}) {
			t.Fatalf("%s emitted %v (%+v); want the architect's worker-restarts-stopped notice alone", what, got, effects)
		}
		if n := effects[0].Notice; n.Kind != NoticeRestartsStopped || n.To != "L-1/architect" || n.Task != "a" || n.Place != 3 || n.Role != Tester ||
			!strings.Contains(n.Why, "escalate") || !strings.Contains(n.Why, "legion claims retry") {
			t.Fatalf("%s told %+v; want the architect's worker-restarts-stopped notice of the tester at step 3 naming escalate and legion claims retry", what, n)
		}
		if len(s.Owed) != 0 || !reflect.DeepEqual(s.Runs, start.Runs) || s.Tasks[0].At != 3 || s.Tasks[0].State != TaskRunning {
			t.Fatalf("%s left owed %+v, runs %+v and task %+v; want the step open on entry 1 and owed nothing", what, s.Owed, s.Runs, s.Tasks[0])
		}
	}

	capped, effects := Step(start, NewWorkerLost(at, lost))
	requireStopped("the third loss of the run", capped, effects)

	retried, effects := retryAt(capped, testerRetry())
	if got := kinds(effects); !slices.Equal(got, []EffectKind{EffectOweEntry, EffectOpen}) {
		t.Fatalf("the controller's retry at the limit emitted %v; want owe_entry and open", got)
	}
	if o := effects[0].Owe; o.Claim != "t" || o.Task != "a" || o.Place != 3 || o.Role != Tester || o.Entry != 1 || o.Resent {
		t.Fatalf("the controller's retry owes %+v; want the tester's same entry 1 at step 3 owed again", o)
	}
	if !reflect.DeepEqual(retried.Runs, start.Runs) || !reflect.DeepEqual(retried.LostWorkers, capped.LostWorkers) {
		t.Fatalf("the retry changed the runs to %+v and the loss points to %+v; want no new entry and the count kept", retried.Runs, retried.LostWorkers)
	}

	delivered, _ := Step(retried, NewDelivered(at+500, effects[0].ID))
	if len(delivered.Owed) != 0 {
		t.Fatalf("the retried start's delivery left %+v owed; want none", delivered.Owed)
	}
	again, effects := Step(delivered, NewWorkerLost(at+1000, lost))
	requireStopped("a loss after the retried start was delivered", again, effects)
	if len(again.LostWorkers) != 4 {
		t.Fatalf("the loss after the retry kept %+v; want a fourth point of the same run", again.LostWorkers)
	}
}

// The move back's stale words are the engine's (intake's staleGeneration and staleEntry, whose
// cases of the move back these were): a run counted zero times is named as its run, and the zero
// run as no run of a step.
func TestBackwardStaleWords(t *testing.T) {
	t.Parallel()
	accepting := func(starts int64) StepEntry { return StepEntry{Task: "a", Kind: "step", Place: 2, Starts: starts} }
	for _, c := range []struct{ name, got, want string }{
		{"another generation", backwardStaleGenerationWords("LEGION-208", 1, 2),
			"the backward move was asked for generation 1 of LEGION-208, and LEGION-208 is on generation 2 now. Read the issue again before you move it back. This move changed nothing."},
		{"a run of accepting that is over", backwardStaleEntryWords("LEGION-208", accepting(1), StepEntry{}),
			"the backward move was asked of run 1 of the step at place 2 of task a of LEGION-208, and LEGION-208 stands at no run of a step now. " +
				"Read the run that stands before you move it back. This move changed nothing."},
		{"a run counted zero times", backwardStaleEntryWords("LEGION-208", accepting(0), accepting(1)),
			"the backward move was asked of run 0 of the step at place 2 of task a of LEGION-208, and LEGION-208 stands at run 1 of the step at place 2 of task a now. " +
				"Read the run that stands before you move it back. This move changed nothing."},
		{"the zero run", backwardStaleEntryWords("LEGION-208", StepEntry{}, accepting(1)),
			"the backward move was asked of no run of a step of LEGION-208, and LEGION-208 stands at run 1 of the step at place 2 of task a now. " +
				"Read the run that stands before you move it back. This move changed nothing."},
	} {
		if c.got != c.want {
			t.Errorf("%s: %q, want %q", c.name, c.got, c.want)
		}
	}
}
