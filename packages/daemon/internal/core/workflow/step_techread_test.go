package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

const (
	trRepo    = "acme/widgets"
	trCritic  = "critic"
	trClaim   = "LEG-7/critic"
	trClaim2  = "LEG-7/critic-2"
	trHeadOne = "1111111111111111111111111111111111111111"
	trHeadTwo = "2222222222222222222222222222222222222222"
)

func TestStepTechread(t *testing.T) {
	t.Parallel()
	for _, c := range techreadSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

func TestIsHeadIsReviewroundsSpelling(t *testing.T) {
	t.Parallel()
	for _, commit := range []string{"", "c0ffee", trHeadOne, strings.Repeat("a", 39), strings.Repeat("a", 41),
		strings.Repeat("A", 40), strings.Repeat("g", 40), "0123456789abcdef0123456789abcdef01234567"} {
		if got, want := isHead(commit), reviewround.IsHead(commit); got != want {
			t.Errorf("isHead(%q) = %v, reviewround.IsHead says %v", commit, got, want)
		}
	}
}

func trPullRequest() PullRequest {
	return PullRequest{Task: "a", State: PullRequestOpen, Head: "h2", Repo: trRepo, Number: 42, ConflictingHead: "h2"}
}

func trConflicting() State {
	return with(atReviewing("", ""), func(s *State) {
		s.PullRequest = trPullRequest()
		s.Runs[3].PullRequest = 42
		s.Owed = []Owed{{Effect: 1, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
		s.LastEffect = 1
	})
}

func TestReviewCompletionAtAConfirmedConflict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		configure func(*State)
		read      bool
	}{
		{name: "approval needs a merge-state read", read: true},
		{name: "merge forward already owed", configure: func(s *State) {
			s.PullRequest.MergeForward = MergeForward{Head: "h2", Role: Implementer, Phase: Reviewing}
		}},
		{name: "issue out of workflow", configure: func(s *State) { s.OutOfWorkflow = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := trConflicting()
			if tc.configure != nil {
				tc.configure(&start)
			}
			oldVote := abAppApproves(21, "h2", 1)
			oldVote.Repo, oldVote.Number = trRepo, 42
			assertReviewChangesNothing(t, start, oldVote)
			got, effects := Step(start, NewReport(200, reviewerCompletion(VerdictPass)))
			row := rowAt(got.Rows, "a", 4, Reviewer)
			if got.Tasks[0].At != 4 || got.PullRequest.Approval != (Approval{Yes: true, Head: "h2"}) ||
				row.Decision.State != DecisionApproved || row.Decision.Head != "h2" || row.Record != "rec-review" ||
				refusalOf(effects) != "" || slices.Contains(effectKinds(effects), EffectEndStep) {
				t.Fatalf("review at a conflict: place=%d, approval=%+v, row=%+v, effects=%v; want a recorded approval still in review",
					got.Tasks[0].At, got.PullRequest.Approval, row, effectKinds(effects))
			}
			wantClose := closeStep(2, reviewerSubject, 1, core.Advanced)
			if len(got.Owed) != 0 || len(effects) == 0 || !reflect.DeepEqual(effects[0], wantClose) {
				t.Errorf("completion did not close its start first: owed=%+v, effects=%v", got.Owed, effects)
			}
			var reads []Effect
			for _, e := range effects {
				if e.Kind == EffectReadMergeState {
					reads = append(reads, e)
				}
			}
			if tc.read {
				if !reflect.DeepEqual(reads, []Effect{trRead(3)}) || row.Decision.Deferred != trDeferred() || got.Tasks[0].Round != 0 {
					t.Errorf("deferred=%+v, reads=%v, round=%d; want one read, the handoff version, and no round obligation",
						row.Decision.Deferred, reads, got.Tasks[0].Round)
				}
			} else if len(reads) != 0 || row.Decision.Deferred != (DeferredStuck{}) {
				t.Errorf("deferred=%+v, reads=%v; want neither", row.Decision.Deferred, reads)
			}
		})
	}

	t.Run("changes does not wait for the conflict read", func(t *testing.T) {
		start := trConflicting()
		got, effects := Step(start, NewReport(200, reviewerCompletion(VerdictFail)))
		row := rowAt(got.Rows, "a", 4, Reviewer)
		if got.Tasks[0].At != 2 || row.Decision.Head != "h2" || row.Decision.State != DecisionChangesRequested ||
			row.Decision.Deferred != (DeferredStuck{}) || !endsFailed(effects) || slices.Contains(effectKinds(effects), EffectReadMergeState) {
			t.Fatalf("changes at a conflict: place=%d, decision=%+v, effects=%v; want return to implementation without a merge-state read",
				got.Tasks[0].At, row.Decision, effectKinds(effects))
		}
	})
}

func trDeferred() DeferredStuck {
	return DeferredStuck{Repo: trRepo, Number: 42, Head: "h2", Record: "rec-review", Version: 1}
}

func trRead(id core.EffectID) Effect {
	return Effect{ID: id, Kind: EffectReadMergeState, Read: PullRequestKey{Repo: trRepo, Number: 42}}
}

<<<<<<< HEAD
func trReviewStep(plan bool) State {
||||||| merged common ancestors
// trReviewStep is task r of LEG-7 at its second place, a step of role critic whose run kept the type
// review, the critic's first entry given there.
func trReviewStep(plan bool) State {
=======
// trReviewStep is task r of LEG-7 at its second place, a step of role critic whose run kept the type
// review, the critic's first entry given there.
func trReviewStep() State {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	return with(atTesting(), func(s *State) {
		s.PullRequest = PullRequest{}
		s.Tasks = []Task{{ID: "r", At: 2, State: TaskRunning, Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: StepPhase, Role: trCritic, Claim: trClaim, Type: TypeReview},
			{Phase: Testing, Role: Tester, Claim: cTester},
		}}}
		s.Runs = []Run{{Task: "r", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "r", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Given: true, ReviewType: true}}
		s.Rows = []Row{{Task: "r", Place: 1, Role: Implementer, Claim: cImplementer, Commit: "h2", Completed: 100}}
	})
}

func trCriticReport(commit string) Report {
	return Report{Key: "critic", Claim: trClaim, Role: trCritic, Task: "r", Generation: 3, Serving: 3, Entry: 1,
		Commit: commit, Verdict: VerdictPass, Summary: "reviewed"}
}

func trCriticRow(commit string) Row {
	return Row{Task: "r", Place: 2, Role: trCritic, Claim: trClaim, Commit: commit, Verdict: VerdictPass, Summary: "reviewed", Completed: 200}
}

func trMovedOn(start State, r Report, row Row) State {
	return with(start, func(s *State) {
		s.Applied = []Applied{{Key: r.Key}}
		s.Rows = append(s.Rows[:1], row)
		s.MovedAt = 200
		s.Tasks[0].At = 3
		s.Runs = append(s.Runs, Run{Task: "r", Place: 3, Role: Tester, Claim: cTester, Entry: 1, Given: true})
		s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "r", Place: 3, Role: Tester, Entry: 1}}
		s.LastEffect = 4
	})
}

func trTesterOwed(commit string, entry int64) []Effect {
	return []Effect{
		{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "r", Place: 3, Phase: Testing, Entry: 1,
			Report: Handoff{Role: trCritic, Head: commit, Verdict: VerdictPass, Summary: "reviewed"}}},
		openStep(2, "LEG-7/r/3/tester/1", 1),
		finished(3, "r", 2, trCritic, StepPhase, "reviewed", VerdictPass),
		stepEnd(4, StepRecord{Task: "r", Place: 2, Role: trCritic, Claim: trClaim, Entry: entry, Result: ResultPassed, Commit: commit}),
	}
}

func techreadSequences() []sequence {
	implementerLeft := with(trConflicting(), func(s *State) {
		s.Rows[1] = Row{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer}
		s.Owed = nil
		s.LastEffect = 0
	})
	reviewerBefore := Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, Commit: "h1", Record: "rec-review", Version: 1,
		Report: reviewBody, Session: "s-reviewer", Completed: 90, Decision: ReviewDecision{Deferred: DeferredStuck{Repo: trRepo,
			Number: 42, Head: "h1", Record: "rec-review", Version: 1}}, ReviewedHead: "h1",
		Reviews: []ReviewRead{{Claim: cReviewer, Head: "h1", Entry: 1}}}
	reviewerKept := Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, ReviewedHead: "h1",
		Reviews: []ReviewRead{{Claim: cReviewer, Head: "h1", Entry: 1}}}
	reentering := with(atTesting(), func(s *State) {
		s.PullRequest = trPullRequest()
		s.Rows = append(s.Rows, reviewerBefore)
	})
	unserved := trCriticReport("c0ffee")
	unserved.Entry = 0
<<<<<<< HEAD
	emptied := with(trReviewStep(false), func(s *State) { s.Runs[1].Given = false })
	untyped := with(trReviewStep(false), func(s *State) {
		s.Runs[1].ReviewType = false
		s.Tasks[0].Line[1].Type = ""
	})
	secondAgent := with(trReviewStep(true), func(s *State) {
||||||| merged common ancestors
	emptied := with(trReviewStep(false), func(s *State) { s.Runs[1].Given = false })
	untyped := with(trReviewStep(false), func(s *State) { s.Runs[1].ReviewType = false })
	// secondAgent is task r at the critic's second entry, on another agent's claim than the first's: the
	// entry gave the row the entering agent's own newest review for its commit, and it has none.
	secondAgent := with(trReviewStep(true), func(s *State) {
=======
	emptied := with(trReviewStep(), func(s *State) { s.Runs[1].Given = false })
	untyped := with(trReviewStep(), func(s *State) { s.Runs[1].ReviewType = false })
	// secondAgent is task r at the critic's second entry, on another agent's claim than the first's: the
	// entry gave the row the entering agent's own newest review for its commit, and it has none.
	secondAgent := with(trReviewStep(), func(s *State) {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
		s.Runs = []Run{s.Runs[0], {Task: "r", Place: 2, Role: trCritic, Claim: trClaim2, Entry: 1, Given: true, ReviewType: true},
			{Task: "r", Place: 2, Role: trCritic, Claim: trClaim, Entry: 2, Given: true, ReviewType: true}}
		s.Rows = append(s.Rows, Row{Task: "r", Place: 2, Role: trCritic, Claim: trClaim2,
			Reviews: []ReviewRead{{Claim: trClaim2, Head: trHeadOne, Entry: 1}}})
	})
	secondReport := trCriticReport(trHeadTwo)
	secondReport.Entry = 2
	secondRow := trCriticRow(trHeadTwo)
	secondRow.Decision = ReviewDecision{State: DecisionApproved, Head: trHeadTwo, Entry: 2}
	secondRow.ReviewedHead = trHeadTwo
	secondRow.Reviews = []ReviewRead{{Claim: trClaim, Head: trHeadTwo, Entry: 2}, {Claim: trClaim2, Head: trHeadOne, Entry: 1}}
<<<<<<< HEAD
	keptOne := trCriticRow("c0ffee")
	keptOne.Decision = ReviewDecision{State: DecisionApproved, Head: "c0ffee", Entry: 1}
	keptOne.ReviewedHead = "c0ffee"
	nonHead := trCriticRow("c0ffee")
	nonHead.Decision = ReviewDecision{State: DecisionApproved, Head: "c0ffee", Entry: 1}
	waiting := with(trConflicting(), func(s *State) {
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
		s.PullRequest.MergeState, s.PullRequest.Checks = "dirty", "unit pending"
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
		s.Rows[3].Decision.Deferred = trDeferred()
		s.Owed, s.LastEffect = nil, 3
	})
	expiry := func(s State) Event {
		return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: s.PullRequest, Cause: CauseDeferredReviewExpired})
	}
	ended := func(s State) State { return with(s, func(s *State) { s.Rows[3].Decision.Deferred = DeferredStuck{} }) }
	waitEnded := ended(waiting)
	expiredStuck := with(waitEnded, func(s *State) {
		d := &s.Rows[3].Decision
		d.ToldHead, d.ToldState, d.Told = "h2", "dirty", []StuckTold{{State: "dirty"}}
		s.LastEffect = 4
	})
	waitElsewhere := with(waiting, func(s *State) { s.Rows[3].Decision.Deferred.Head = "h1" })
	waitOwed := with(waiting, func(s *State) {
		s.PullRequest.MergeForward = MergeForward{Head: "h2", Role: Implementer, Phase: Reviewing}
	})
	waitOffRound := with(waiting, func(s *State) { s.Tasks[0].At = 3 })
	waitLingers := with(waiting, func(s *State) { s.Lingers = true })
	const trDirty = "the reviewer approved head h2 on pull request acme/widgets#42, and GitHub reports that head dirty rather than one it would merge. unit pending. The issue waits in reviewing until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open"
||||||| merged common ancestors
	keptOne := trCriticRow("c0ffee")
	keptOne.ReviewedHead = "c0ffee"
=======
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

	return []sequence{
		{
			name:    "the expiry of the wait the reviewer's row holds ends it and tells the owner the round is stuck, once",
			control: "the expiry must end the matching wait itself and never tell for it twice",
			start:   waiting,
			steps: []step{
				{expiry(waiting), expiredStuck, []Effect{{ID: 4, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeReviewStuck,
					Task: "a", Place: 4, Summary: byDeferredReviewExpired, Why: trDirty, Topic: reviewerTopic}}}},
				{expiry(expiredStuck), expiredStuck, nil},
			},
		},
		{
			name:    "an expiry of a wait the reviewer's row no longer holds decides nothing",
			control: "the expiry tells the round stuck without matching the wait it names",
			start:   waitEnded,
			steps:   []step{{expiry(waitEnded), waitEnded, nil}},
		},
		{
			name:    "an expiry of the wait at the pull request's head leaves a wait of another head and tells nobody",
			control: "the expiry drops and tells a wait it does not name",
			start:   waitElsewhere,
			steps:   []step{{expiry(waitElsewhere), waitElsewhere, nil}},
		},
		{
			name:    "the expiry of a wait whose conflicting head is owed a merge forward ends it and tells nobody",
			control: "the expiry leaves the wait or sends a notice while a merge forward is owed",
			start:   waitOwed,
			steps:   []step{{expiry(waitOwed), ended(waitOwed), nil}},
		},
		{
			name:    "the expiry of a wait whose task's round does not stand ends it and tells nobody",
			control: "the expiry keeps a wait its spent key cannot reach again or tells a round that does not stand",
			start:   waitOffRound,
			steps:   []step{{expiry(waitOffRound), ended(waitOffRound), nil}},
		},
		{
			name:    "the expiry of a wait while the tree lingers leaves it pending and tells nobody",
			control: "a lingering tree's expiry ends the wait or tells",
			start:   waitLingers,
			steps:   []step{{expiry(waitLingers), waitLingers, nil}},
		},
		{
			name:    "a report of a phase the task left, at the conflicting head, defers nothing on its row",
			control: "the deferral is judged on a completion that is not current",
			start:   implementerLeft,
			steps: []step{
				{NewReport(200, implementerReport()), with(implementerLeft, func(s *State) {
					s.Applied = []Applied{{Key: "implementer", Report: implBody}}
					s.Rows[1] = implementerRow(200)
					s.MovedAt = 200
					s.LastEffect = 1
				}), []Effect{{ID: 1, Kind: EffectReportStep, Step: StepRecord{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer,
					Entry: 1, Record: "rec-impl"}}}},
			},
		},
		{
			name: "entering the reviewer's place again clears its deferred read with its decision and keeps its reviewed commits",
			control: "enter keeps the row's decision, and with it the deferred read; and enter clears the row's reviewed " +
				"commit and review history",
			start: reentering,
			steps: []step{
				{NewReport(200, testerPass()), with(afterTesterPass(), func(s *State) {
					s.PullRequest = trPullRequest()
					s.Rows = append(s.Rows, reviewerKept)
				}), reviewerOwed(1)},
			},
		},
		{
			name:    "a review step keeps no commit that is not spelled as a head",
			control: "a custom role's commit is not held to a head's spelling",
			start:   trReviewStep(),
			steps: []step{
				{NewReport(200, trCriticReport("c0ffee")), trMovedOn(trReviewStep(), trCriticReport("c0ffee"), trCriticRow("c0ffee")),
					trTesterOwed("c0ffee", 1)},
			},
		},
		{
<<<<<<< HEAD
			name:    "a review completion without an entry is refused without writing the decision",
			control: "a missing report entry authorizes the default run",
			start:   trReviewStep(false),
||||||| merged common ancestors
			name:    "a review step's completion of no entry keeps no commit",
			control: "the completion's entry is not compared with the run's",
			start:   trReviewStep(false),
=======
			name:    "a review step's completion of no entry keeps no commit",
			control: "the completion's entry is not compared with the run's",
			start:   trReviewStep(),
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			steps: []step{
<<<<<<< HEAD
				{NewReport(200, unserved), refused(trReviewStep(false), 1),
					[]Effect{refuse(1, 409, "HANDOFF_STALE_ENTRY", "this verdict is not of the review step's current run")}},
||||||| merged common ancestors
				{NewReport(200, unserved), trMovedOn(trReviewStep(false), unserved, trCriticRow("c0ffee")), trTesterOwed("c0ffee", 1)},
=======
				{NewReport(200, unserved), trMovedOn(trReviewStep(), unserved, trCriticRow("c0ffee")), trTesterOwed("c0ffee", 1)},
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			},
		},
		{
			name:    "a review completion from a run whose given task was emptied is refused",
			control: "a run that was not given can write a verdict",
			start:   emptied,
			steps: []step{
				{NewReport(200, trCriticReport("c0ffee")), refused(emptied, 1),
					[]Effect{refuse(1, 403, "VERDICT_CALLER_FORBIDDEN", "only the claim of the running review step can report its verdict")}},
			},
		},
		{
			name:    "a step whose run kept another type than review keeps no commit",
			control: "the run's kept type is not read",
			start:   untyped,
			steps: []step{
				{NewReport(200, trCriticReport("c0ffee")), trMovedOn(untyped, trCriticReport("c0ffee"), trCriticRow("c0ffee")),
					trTesterOwed("c0ffee", 1)},
			},
		},
		{
			name:    "a review step keeps each agent's newest review under the run's claim and entry",
			control: "the new review replaces the row's history or the row keeps only one commit",
			start:   secondAgent,
			steps: []step{
				{NewReport(200, secondReport), trMovedOn(secondAgent, secondReport, secondRow), trTesterOwed(trHeadTwo, 2)},
			},
		},
<<<<<<< HEAD
		{
			name:    "a review step of a role the plan defines keeps no commit that is not spelled as a head",
			control: "the plan role's commit is not held to a head's spelling",
			start:   trReviewStep(true),
			steps: []step{
				{NewReport(200, trCriticReport("c0ffee")), trMovedOn(trReviewStep(true), trCriticReport("c0ffee"), nonHead),
					trTesterOwed("c0ffee", 1)},
			},
		},
||||||| merged common ancestors
		{
			name:    "a review step of a role the plan defines keeps no commit that is not spelled as a head",
			control: "the plan role's commit is not held to a head's spelling",
			start:   trReviewStep(true),
			steps: []step{
				{NewReport(200, trCriticReport("c0ffee")), trMovedOn(trReviewStep(true), trCriticReport("c0ffee"), trCriticRow("c0ffee")),
					trTesterOwed("c0ffee", 1)},
			},
		},
=======
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
}
