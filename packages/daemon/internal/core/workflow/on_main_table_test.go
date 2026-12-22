package workflow

import (
	"slices"
	"strings"
	"testing"
)

// "On main" is one per-task fact, R7's two ways at once (onMain). A task whose own pull request is
// open, whose last passed head the loader found on the issue's base branch (PassedHeadOnMain), stands
// as every rule of merged work reads it. Each case runs with the fact and again without it, the
// control: the case and its control differ in that field alone. The copy is Cores/Workflow (onMain,
// Types.lean's passedHeadOnMain).

// onMainFact sets, or clears, the fact on each task of s named in ids.
func onMainFact(s State, on bool, ids ...string) State {
	s.Tasks = slices.Clone(s.Tasks)
	for i := range s.Tasks {
		if slices.Contains(ids, s.Tasks[i].ID) {
			s.Tasks[i].PassedHeadOnMain = on
		}
	}
	return s
}

func TestOnMainTable(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	reviewWait := msWaitingReview([]LineStep{msImplStep("i"), msReviewStep})
	reviewWait.PullRequest.State, reviewWait.Tasks[0].PullState = PullRequestOpen, PullRequestOpen
	withLegacyVote := with(reviewWait, func(s *State) { s.Rows[0].Decision.Review = 31 })
	withEarlierCompletion := with(reviewWait, func(s *State) { s.Runs[0].Entry = 2 })
	for _, c := range []struct {
		name string
		// start is the state with every own pull request open; the fact is set on the tasks of on.
		start State
		on    []string
		event Event
		// want is the dump with the fact, control the dump without it.
		want    []string
		control []string
	}{
		// Row 7: an attester fails a done input whose work a person merged to main.
		{name: "a_failure_naming_only_work_on_main_is_refused",
			start: msNoFailed(PullRequestOpen, PullRequestOpen), on: []string{"a", "c"},
			event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task t: at=1 state=running wait= pass=0 pull=open joinAttempt=1",
				"evidence a<-t pass", "evidence c<-t pass",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task t: at=1 state=running wait= pass=1 pull=open joinAttempt=1",
				"evidence a<-t pass", "evidence c<-t pass",
				"effect owe_task task=t place=1", "effect open", "effect notice",
				"effect end_step task=t result=failed returnedTo=1"}},
		// Sites 2a and 3: a task's own tester fails it where its work is on main.
		{name: "an_own_testers_failure_of_work_on_main_is_refused",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, true), on: []string{"m"},
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=running wait= pass=0 pull=open joinAttempt=0",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"},
			control: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice",
				"effect end_step task=m result=failed returnedTo=1"}},
		{name: "changes_completion_cannot_return_attested_work_on_main",
			start: msIntegration(PullRequestOpen, ReviewDecision{}, nil),
			on:    []string{"a"},
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1", VerdictFail)),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"},
			control: []string{"task a: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1",
				"evidence a<-c fail",
				"effect owe_task task=a place=1", "effect open", "effect end_step task=c result=failed returnedTo=0"}},
		// Site 1, the settle's stale join, reads no on-main fact: it rejoins an attester on main as main
		// does (merged_stands_table's site1 cases).
		// Site 5, a passed task's own pull request event before its line's end, reads no on-main fact
		// either: a passed task holds no completion, on main or not (the review of
		// cybermonklabs/legion#11055, F1), as merged_stands_table's site5_passed_open_moves_nothing and
		// site5_control_running_open state.
		// The merge's gate of a task whose read lacks an input: on main it opens, and the move into the
		// merge takes no merge, since the task's own pull request is open (takesMergeAtMove), so its
		// merger's start is owed as usual (the copy's OnMainProbe trace).
		{name: "the_merge_gate_of_a_task_on_main_opens",
			start: mergedGateAt(mergedGateLacking, PullRequestOpen, false, mergedGatePull(PullRequestOpen, false)),
			on:    []string{"m"},
			event: NewSettle(300),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task m: at=2 state=running wait= pass=0 pull=open joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice",
				"effect end_step task=m result=passed returnedTo=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"effect owe_task task=m place=1", "effect open"}},
		// The settle's Reviewing hold: x implements and waits for attestation at its review, approved at
		// another head than its own pull request's; on main its wait is not held for the review, and it moves
		// on, binding the approval (msBindX). The settle's next pass finds x passed and asks the ancestry
		// read of its head (finishAttested).
		{name: "the_reviewing_hold_of_a_task_on_main_is_not_held",
			start: reviewWait,
			on:    []string{"x"}, event: NewSettle(300),
			want: []string{"task x: at=2 state=passed wait= pass=0 pull=open joinAttempt=0",
				"effect bind_approval task=x head=x1 entry=1 pull=12", "effect notice",
				"effect end_step task=x result=passed returnedTo=0", "effect read_attestations"},
			control: []string{"task x: at=2 state=running wait=attestation pass=0 pull=open joinAttempt=0"}},
		{name: "an_on_main_review_does_not_bind_a_stored_GitHub_approval",
			start: withLegacyVote,
			on:    []string{"x"}, event: NewSettle(300),
			want: []string{"task x: at=2 state=passed wait= pass=0 pull=open joinAttempt=0",
				"effect notice", "effect end_step task=x result=passed returnedTo=0", "effect read_attestations"},
			control: []string{"task x: at=2 state=running wait=attestation pass=0 pull=open joinAttempt=0"}},
		{name: "an_on_main_review_does_not_bind_an_earlier_entrys_approval",
			start: withEarlierCompletion,
			on:    []string{"x"}, event: NewSettle(300),
			want: []string{"task x: at=2 state=passed wait= pass=0 pull=open joinAttempt=0",
				"effect notice", "effect end_step task=x result=passed returnedTo=0", "effect read_attestations"},
			control: []string{"task x: at=2 state=running wait=attestation pass=0 pull=open joinAttempt=0"}},
		// returnsLacking: c passed, and its read of its own head lacks its input a.
		{name: "a_passed_task_on_main_whose_read_lacks_an_input_is_not_returned",
			start: ownHeadReadPlan(ownHeadLacking, PullRequestOpen), on: []string{"c"}, event: NewSettle(100),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=passed wait= pass=0 pull=open joinAttempt=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=running wait= pass=1 pull=open joinAttempt=0", "effect owe_task task=c place=1", "effect open"}},
		// rejoinsUnread: t attests, passed, with no run whose read could be asked.
		{name: "a_passed_attester_on_main_with_no_run_is_not_rejoined",
			start: unreadAttester(false), on: []string{"t"}, event: NewSettle(100),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=passed wait= pass=0 pull= joinAttempt=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait=join pass=1 pull= joinAttempt=1", "effect join task=t attempt=1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(onMainFact(c.start, true, c.on...), c.event)
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, c.want) {
				t.Errorf("with the fact the step answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.want, "\n  "))
			}
			if c.control == nil {
				return
			}
			got, effects = Step(onMainFact(c.start, false, c.on...), c.event)
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, c.control) {
				t.Errorf("the control (no fact) answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.control, "\n  "))
			}
		})
	}
}
