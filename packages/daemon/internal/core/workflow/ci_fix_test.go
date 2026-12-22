package workflow

import (
	"cmp"
	"slices"
	"testing"
)

func TestCIFailureStartsOriginalImplementerBesideReview(t *testing.T) {
	for _, tc := range []struct {
		name, head, ciCase string
		state, reason      string
		ended, start       bool
	}{
		{name: "current finished job", head: "current", ciCase: "failure", ended: true, start: true},
		{name: "successful job with conflicting evidence", head: "current", ciCase: "success", ended: true, state: "unknown", reason: "pass_and_fail"},
		{name: "skipped job", head: "current", ciCase: "skipped", ended: true, state: "no", reason: "no_result"},
		{name: "job still running", head: "current", ciCase: "not_completed"},
		{name: "agent result", head: "current", ended: true},
		{name: "previous commit", head: "old", ciCase: "failure", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Tasks: []Task{{ID: "a", State: TaskRunning, At: 2,
				PullHead: "current", PullState: PullRequestOpen, Line: []LineStep{
					{Phase: Implementing, Role: Implementer, Claim: "impl-claim", Implements: true},
					{Phase: Reviewing, Role: Reviewer, Claim: "review-claim", Attests: true},
				}}}, Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "impl-claim", Entry: 1},
				{Task: "a", Place: 2, Role: Reviewer, Claim: "review-claim", Entry: 1}},
				Tested: []TestedStates{statesHeld("a", tc.head, true, []string{"unit"},
					CheckState{Check: "unit", State: cmp.Or(tc.state, "no"), Reason: cmp.Or(tc.reason, "fail"), CICase: tc.ciCase, Ended: tc.ended})}}
			next, effects := Step(s, NewSettle(10))
			if got := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == 1 && e.Owe.Claim == "impl-claim" && e.Owe.Entry == 2
			}); got != tc.start {
				t.Fatalf("start of original implementer = %t, want %t; effects: %+v", got, tc.start, effects)
			}
			if next.Tasks[0].At != 2 || slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectEndStep && e.Step.Task == "a" && e.Step.Place == 2
			}) {
				t.Fatalf("review was moved or ended: task %+v; effects %+v", next.Tasks[0], effects)
			}
			_, replay := Step(next, NewSettle(11))
			if slices.ContainsFunc(replay, func(e Effect) bool { return e.Kind == EffectOweTask }) {
				t.Fatalf("same evidence started another step: %+v", replay)
			}
		})
	}
}

func TestCIFailureUsesOnlyTheTasksOpenPullRequest(t *testing.T) {
	for _, tc := range []struct {
		name, pullState  string
		passedHeadOnMain bool
		wantFix          bool
	}{
		{name: "a joined commit without a pull request"},
		{name: "a closed pull request", pullState: PullRequestClosed},
		{name: "an open pull request despite older work on main", pullState: PullRequestOpen, passedHeadOnMain: true, wantFix: true},
		{name: "the task's own pull request merged", pullState: PullRequestMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := Task{ID: "a", State: TaskRunning, At: 2, JoinedHead: "h", PullState: tc.pullState, PassedHeadOnMain: tc.passedHeadOnMain,
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true},
					{Phase: Reviewing, Role: Reviewer, Claim: "r"}}}
			if tc.pullState != "" {
				task.PullHead = "h"
			}
			s := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Tasks: []Task{task},
				Tested: []TestedStates{statesHeld("a", "h", true, []string{"ci"},
					CheckState{Check: "ci", State: "no", CICase: "failure", Ended: true})}}
			next, effects := Step(s, NewTesting(10, CauseState, TestingWait{}))
			if (next.Tasks[0].CIFix != nil) != tc.wantFix {
				t.Fatalf("CI repair = %+v, want start %t for task %+v; effects %+v", next.Tasks[0].CIFix, tc.wantFix, task, effects)
			}
		})
	}
}

func TestCIFixBoundUsesOnlyTheTasksOwnMerge(t *testing.T) {
	for _, pull := range []string{PullRequestOpen, PullRequestMerged} {
		t.Run(pull, func(t *testing.T) {
			s := State{Issue: "LEG-7", Generation: 1, Owner: "owner", LeavesCI: true,
				Tasks: []Task{{ID: "a", State: TaskRunning, At: 2, PullState: pull, PullHead: "h", PassedHeadOnMain: true,
					Line: []LineStep{{Phase: Implementing, Role: Implementer, Implements: true}, {Phase: Reviewing, Role: Reviewer}}}},
				Tested: []TestedStates{statesHeld("a", "h", true, []string{"ci"},
					CheckState{Check: "ci", State: "no", CICase: "not_completed"})}}
			_, effects := Step(s, NewTesting(10, CauseWaitBound, TestingWait{Task: "a", Tested: "h", FixCheck: "ci", Generation: 1}))
			got := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.Kind == NoticeCIFailed && e.Notice.To == s.Owner
			})
			if want := pull == PullRequestOpen; got != want {
				t.Fatalf("owner notified = %t, want %t for pull request %s; effects %+v", got, want, pull, effects)
			}
		})
	}
}

func TestLastStepWaitsForDispatchToNameTheHeadsChecks(t *testing.T) {
	start := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Tasks: []Task{{
		ID: "a", State: TaskRunning, At: 1, PullHead: "head", PullState: PullRequestOpen,
		Line: []LineStep{{Phase: Testing, Role: Tester}, {Phase: Retro, Role: Implementer}},
	}}}
	st := &stepping{s: start}
	st.moveOn(0, Handoff{}, Notice{}, StepRecord{Task: "a", Place: 1, Role: Tester, Entry: 1})
	if got := st.s.Tasks[0]; got.Wait != WaitCI || got.At != 1 {
		t.Fatalf("the task moved past testing before Dispatch published its check set: %+v", got)
	}
	st.s.Tested = []TestedStates{statesHeld("a", "head", true, []string{})}
	st.settleCI()
	if got := st.s.Tasks[0]; got.Wait != "" || got.At != 2 {
		t.Fatalf("an explicitly empty check set did not release the pass: %+v", got)
	}
}

func TestACompletedInputCanBeAttestedWhileItsCIWaits(t *testing.T) {
	s := State{Issue: "LEG-7", Generation: 1, Attests: true, LeavesCI: true, Tasks: []Task{{
		ID: "a", State: TaskRunning, At: 1, PullHead: "head", PullState: PullRequestOpen,
		Line: []LineStep{{Phase: Implementing, Role: Implementer, Implements: true}},
	}}}
	st := &stepping{s: s}
	st.moveOn(0, Handoff{}, Notice{}, StepRecord{Task: "a", Place: 1, Role: Implementer, Entry: 1})
	st.finishAttested()
	if got := st.s.Tasks[0]; got.State != TaskPassed || got.PassedHead != "head" {
		t.Fatalf("the input must keep its implementation pass while CI stops it from becoming done: %+v", got)
	}
}

func TestCIHeadMoveKeepsTheReviewReturnWhileTheFixWaits(t *testing.T) {
	for _, target := range []int64{1, 2} {
		task := Task{ID: "a", State: TaskRunning, At: 3, Wait: WaitCI, PullHead: "new", PullState: PullRequestOpen,
			Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "impl", Implements: true},
				{Phase: Testing, Role: Tester, Claim: "test"}, {Phase: Reviewing, Role: Reviewer, Claim: "review"}},
			CIFix: &CIFix{Place: 1, Head: "old", Deferred: true, Checks: []string{"ci"},
				StepReport: Handoff{Role: Reviewer, Summary: "repair the broken use case"}}}
		if target == 1 {
			task.CIFix.Received = true
		} else {
			task.CIFix.ReturnTo = target
		}
		s := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Tasks: []Task{task},
			Tested: []TestedStates{statesHeld("a", "new", true, []string{"ci"}, CheckState{Check: "ci", State: "yes", CICase: "success", Ended: true})}}
		got, effects := Step(s, NewSettle(10))
		if task := got.Tasks[0]; task.At != target || task.CIFix != nil || task.Pass != 1 ||
			!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Place == target }) {
			t.Fatalf("the head move lost the return to %d: task %+v; effects %+v", target, task, effects)
		}
	}
}

func TestCIFixReportRefusesAForwardReturn(t *testing.T) {
	s := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Tasks: []Task{{ID: "a", State: TaskRunning, At: 3,
		PullHead: "head", PullState: PullRequestOpen,
		Line:  []LineStep{{Phase: Planning, Role: Planner}, {Phase: Implementing, Role: Implementer, Implements: true}, {Phase: Reviewing, Role: Reviewer}},
		CIFix: &CIFix{Place: 2, Entry: 2, Claim: "impl", Head: "head", Checks: []string{"ci"}}}}}
	r := Report{Key: "fix-report", Task: "a", Role: Implementer, Claim: "impl", Entry: 2, Generation: 1, Serving: 1,
		Commit: "head", Verdict: VerdictFail}
	for _, target := range []int64{3, 7} {
		r.ReturnTo = target
		got, effects := Step(s, NewReport(10, r))
		if got.Tasks[0].CIFix.EndHead != "" ||
			!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse && e.Refuse.Code == "RETURN_REFUSED" }) {
			t.Fatalf("the fix accepted return target %d: task %+v; effects %+v", target, got.Tasks[0], effects)
		}
	}
	r.Key, r.ReturnTo = "corrected-fix-report", 1
	got, effects := Step(s, NewReport(20, r))
	if f := got.Tasks[0].CIFix; f == nil || f.EndHead != "head" || f.ReturnTo != 1 {
		t.Fatalf("the fix could not name the earlier planning step: task %+v; effects %+v", got.Tasks[0], effects)
	}
}

func TestAHeadMoveDoesNotSpendTheCompletion(t *testing.T) {
	task := Task{ID: "a", State: TaskPassed, At: 1, PullState: PullRequestOpen, PullHead: "old",
		Line:  []LineStep{{Phase: Implementing, Role: Implementer, Claim: "impl", Implements: true}},
		CIFix: &CIFix{Place: 1, Entry: 2, Claim: "impl", Head: "old", Checks: []string{"ci"}}}
	r := Report{Key: "same-completion", Task: task.ID, Role: Implementer, Claim: "impl", Generation: 1,
		Serving: 1, Entry: 2, Commit: "pushed", Verdict: VerdictPass, Body: `{"head":"pushed"}`}
	s := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Attests: true, Tasks: []Task{task}}
	got, effects := Step(s, NewReport(10, r))
	if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse && e.Refuse.Code == "HANDOFF_CI_HEAD_CHANGED" }) {
		t.Fatalf("completion was not refused against the old pull request head: %+v", effects)
	}
	if len(got.Applied) != 0 {
		t.Errorf("the stale head spent the completion key %q before its retry", r.Key)
	}
	got.Tasks[0].PullHead = r.Commit
	got, effects = Step(got, NewReport(20, r))
	if len(got.Applied) != 1 || got.Applied[0].Key != r.Key ||
		slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse }) {
		t.Fatalf("the same completion was not taken after the pull request head was observed: %+v", effects)
	}
}

func TestPassedSingleStepInputPublishesTheRepairHead(t *testing.T) {
	input := Task{ID: "a", State: TaskPassed, At: 1, PullState: PullRequestOpen, PullHead: "fixed", PassedHead: "old", JoinedHead: "old",
		Line:  []LineStep{{Phase: Implementing, Role: Implementer, Implements: true}},
		CIFix: &CIFix{Place: 1, Entry: 2, Claim: "impl", Head: "old", Checks: []string{"ci"}}}
	dependent := Task{ID: "b", Needs: []string{"a"}}
	s := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, Attests: true, Tasks: []Task{input, dependent}}
	got, effects := Step(s, NewReport(10, Report{Key: "the-fix", Task: "a", Role: Implementer, Claim: "impl",
		Entry: 2, Generation: 1, Serving: 1, Commit: "fixed", Verdict: VerdictPass}))
	inputs, ready := joinInputs(got.Tasks, got.Tasks[1])
	if !ready || !slices.Equal(inputs, []Input{{Key: "a", Head: "fixed"}}) {
		t.Fatalf("dependent receives %+v (ready %t), want the repaired input; task %+v; effects %+v", inputs, ready, got.Tasks[0], effects)
	}
}

func TestCIFailureWithoutAnAttesterOnlyNotifiesTheOwner(t *testing.T) {
	task := Task{ID: "accept", State: TaskPassed, At: 1, PullState: PullRequestOpen, PullHead: "head",
		Line: []LineStep{{Phase: Accepting, Role: Architect}}}
	s := State{Issue: "LEG-7", Generation: 1, Owner: "sami", LeavesCI: true, Tasks: []Task{task},
		Tested: []TestedStates{statesHeld(task.ID, "head", true, []string{"ci"},
			CheckState{Check: "ci", State: "no", Reason: "fail", CICase: "failure", Ended: true})}}
	got, effects := Step(s, NewSettle(10))
	if next := got.Tasks[0]; next.State != TaskPassed || next.At != task.At || next.Pass != task.Pass ||
		slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask || e.Kind == EffectEndStep }) {
		t.Fatalf("the failure reopened an acceptance that was not an attesting step: %+v, effects %+v", next, effects)
	}
	if len(effects) != 1 || effects[0].Kind != EffectNotice || effects[0].Notice.Kind != NoticeCIFailed ||
		effects[0].Notice.Task != task.ID || effects[0].Notice.To != s.Owner {
		t.Fatalf("the owner's CI notice is missing: %+v", effects)
	}
	_, replay := Step(got, NewSettle(11))
	if len(replay) != 0 {
		t.Fatalf("the failure notified the owner twice: %+v", replay)
	}
}

func TestPrimaryHandoffWaitsForOwnActiveCIRepairOfSameAgent(t *testing.T) {
	for _, tc := range []struct {
		name, reviewAgent string
		wantWait          bool
	}{
		{name: "different-agent control", reviewAgent: "reviewer"},
		{name: "shared agent", reviewAgent: "implementer", wantWait: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{Issue: "LEG-7", Generation: 1, LeavesCI: true, RunningAgentsKnown: true,
				Tasks: []Task{{ID: "a", At: 2, State: TaskRunning, Wait: WaitAgent, PullState: PullRequestOpen, PullHead: "head",
					Line: []LineStep{
						{Phase: Implementing, Role: Implementer, Claim: "impl", Agent: "implementer", Implements: true},
						{Phase: Reviewing, Role: Reviewer, Claim: "review", Agent: tc.reviewAgent},
					}}},
				Tested: []TestedStates{statesHeld("a", "head", true, []string{"unit"},
					CheckState{Check: "unit", State: "no", CICase: "failure", Ended: true})}}
			s, effects := Step(s, NewSettle(100))
			fix := s.Tasks[0].CIFix
			if fix == nil || fix.Entry == 0 ||
				!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Place == 1 }) {
				t.Fatalf("settle did not start the implementation repair at place 1: %+v", effects)
			}
			owesReview := func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Place == 2 }
			next, effects := Step(s, NewAwaitAgent(200, Owe{Task: "a", Place: 2, Phase: Reviewing, Role: Reviewer, Claim: "review"}))
			if owed := slices.ContainsFunc(effects, owesReview); owed == tc.wantWait {
				t.Fatalf("owed review=%t, want %t; active occupants: %+v", owed, !tc.wantWait, next.RunningAgents)
			}
			if !tc.wantWait {
				return
			}
			next, effects = Step(next, NewAgentAvailable(210, 1))
			if slices.ContainsFunc(effects, owesReview) || len(next.RunningAgents) != 1 {
				t.Fatalf("the waiter started while the same agent was repairing: %+v; %+v", next.RunningAgents, effects)
			}
			next, _ = Step(next, NewReport(220, Report{Key: "fix", Task: "a", Role: Implementer, Claim: "impl",
				Entry: fix.Entry, Generation: 1, Serving: 1, Commit: "head", Verdict: VerdictPass}))
			next, effects = Step(next, NewAgentAvailable(230, 1))
			if !slices.ContainsFunc(effects, owesReview) || len(next.RunningAgents) != 1 || next.RunningAgents[0].Place != 2 {
				t.Fatalf("the report did not release the agent for review: %+v; %+v", next.RunningAgents, effects)
			}
		})
	}
}
