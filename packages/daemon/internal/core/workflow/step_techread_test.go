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
				// The read follows the open of the technical read's obligation (id 3), whose
				// episode the deferral keeps.
				wantDeferred := trDeferred()
				wantDeferred.Episode = 3
				if !reflect.DeepEqual(reads, []Effect{trRead(4)}) || row.Decision.Deferred != wantDeferred || got.Tasks[0].Round != 0 {
					t.Errorf("deferred=%+v, reads=%v, round=%d; want one read after the technical read's open, the handoff version and its episode, and no round obligation",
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

// trDeferredReview is trConflicting once the reviewer's approving completion at 200 deferred its round
// to a merge-state read of h2, whose obligation is episode 3.
func trDeferredReview() State {
	return with(trApproved(trConflicting(), 4), func(s *State) {
		s.Rows[3].Decision.Deferred = trDeferred()
		s.Rows[3].Decision.Deferred.Episode = 3
	})
}

// trMergeable is GitHub's answer that trPullRequest's head h2 is mergeable.
func trMergeable() PullRequest {
	pr := trPullRequest()
	pr.Mergeability = MergeabilityMergeable
	return pr
}

func trRead(id core.EffectID) Effect {
	return Effect{ID: id, Kind: EffectReadMergeState, Read: PullRequestKey{Repo: trRepo, Number: 42}}
}

// trReviewed is trConflicting once the reviewer's completion at 200 is taken and its wait closed,
// its row holding no decision.
func trReviewed(start State, last core.EffectID) State {
	return with(start, func(s *State) {
		s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
		s.Rows[3] = reviewedRow("", "")
		s.MovedAt = 200
		s.Owed = nil
		s.LastEffect = last
	})
}

// trApproved is start once the reviewer's approving completion at 200 is taken and its wait closed:
// its row holds the approval of head h2, which the task's own pull request reads yes.
func trApproved(start State, last core.EffectID) State {
	return with(trReviewed(start, last), func(s *State) {
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
	})
}

func trReviewStep(plan bool) State {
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
		if plan {
			s.PlanRoles = []string{trCritic}
		}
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
			Number: 42, Head: "h1", Record: "rec-review", Version: 1, Episode: 7}}, ReviewedHead: "h1",
		Reviews: []ReviewRead{{Claim: cReviewer, Head: "h1", Entry: 1}}}
	reviewerKept := Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, ReviewedHead: "h1",
		Reviews: []ReviewRead{{Claim: cReviewer, Head: "h1", Entry: 1}}}
	reentering := with(atTesting(), func(s *State) {
		s.PullRequest = trPullRequest()
		s.Rows = append(s.Rows, reviewerBefore)
		s.TechnicalReads = []WorkPoint{{Kind: ObligationTechnicalRead, Subject: technicalReadPointSubject, Episode: 7}}
		s.LastEffect = 7
	})
	roundOpen := with(trConflicting(), func(s *State) {
		s.Tasks[0].Round = 2
		s.TechnicalReads = []WorkPoint{{Kind: "technical_read", Subject: "LEG-7/b/4/technical-read", Episode: 3}}
		s.LastEffect = 3
	})
	unserved := trCriticReport("c0ffee")
	unserved.Entry = 0
	emptied := with(trReviewStep(false), func(s *State) { s.Runs[1].Given = false })
	untyped := with(trReviewStep(false), func(s *State) {
		s.Runs[1].ReviewType = false
		s.Tasks[0].Line[1].Type = ""
	})
	secondAgent := with(trReviewStep(true), func(s *State) {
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
	keptOne := trCriticRow("c0ffee")
	keptOne.Decision = ReviewDecision{State: DecisionApproved, Head: "c0ffee", Entry: 1}
	keptOne.ReviewedHead = "c0ffee"
	nonHead := trCriticRow("c0ffee")
	nonHead.Decision = ReviewDecision{State: DecisionApproved, Head: "c0ffee", Entry: 1}

	return []sequence{
		{
			name: "a reviewer's approval at the confirmed conflicting head defers the round to a merge-state read behind its technical read, " +
				"and GitHub's mergeable answer for that head closes the read",
			control: "the deferred read is never owed (technicalReadOwed answers false); and the read effect is not emitted; " +
				"and the deferral names no handoff version; or no technical read's obligation opens before the read; " +
				"and the answer closes no technical read, or closes it twice",
			start: trConflicting(),
			steps: []step{
				// The round waits on GitHub, so it opens the read's obligation, not a round.
				{NewReport(200, reviewerCompletion(VerdictPass)), trDeferredReview(), []Effect{closeStep(2, reviewerSubject, 1, core.Advanced),
					{ID: 3, Kind: EffectOpen, Open: core.Open{Kind: "technical_read", Subject: "LEG-7/a/4/technical-read",
						Episode: 3, Owner: owner, WorkLimit: "technical_read"}}, trRead(4)}},
				// GitHub's answer ends the deferred read (answerTechnicalRead): its episode closes answered.
				// The approval still stands on the head the record holds conflicting, whose merge state no
				// read has given, so the round waits quietly on that read (mergeOutcomeOf): it tells nobody
				// and opens no round obligation.
				{NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: trMergeable(), Cause: CauseMergeState}),
					with(trDeferredReview(), func(s *State) {
						s.PullRequest = trMergeable()
						s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
						s.Rows[3].Decision.Deferred = DeferredStuck{}
						s.LastEffect = 5
					}),
					[]Effect{
						{ID: 5, Kind: EffectClose, Close: core.Close{Kind: "technical_read", Subject: "LEG-7/a/4/technical-read",
							Episode: 3, Outcome: core.Answered}},
					}},
			},
		},
		{
			name:    "a technical read and a stale point's withdrawal precede the answered round close",
			control: "the deferred report skips the prior round's close, or the close precedes other effects",
			start:   roundOpen,
			steps: []step{
				{NewReport(200, reviewerCompletion(VerdictPass)), with(trApproved(roundOpen, 8), func(s *State) {
					s.Tasks[0].Round = 0
					s.TechnicalReads = nil
					s.Rows[3].Decision.Deferred = trDeferred()
					s.Rows[3].Decision.Deferred.Episode = 5
				}), []Effect{closeStep(4, reviewerSubject, 1, core.Advanced),
					{ID: 5, Kind: EffectOpen, Open: core.Open{Kind: "technical_read", Subject: "LEG-7/a/4/technical-read",
						Episode: 5, Owner: owner, WorkLimit: "technical_read"}},
					trRead(6),
					{ID: 7, Kind: EffectMoot, Moot: core.Moot{Kind: "technical_read", Subject: "LEG-7/b/4/technical-read",
						Episode: 3, By: core.NoLongerWanted}},
					roundAnswered(8, "a", 2)}},
			},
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
			name: "entering the reviewer's place again withdraws the deferred read and keeps its reviewed commits",
			control: "enter keeps the row's decision or its now-orphaned obligation; and enter clears the row's reviewed " +
				"commit and review history",
			start: reentering,
			steps: []step{
				{NewReport(200, testerPass()), with(afterTesterPass(), func(s *State) {
					s.PullRequest = trPullRequest()
					s.Rows = append(s.Rows, reviewerKept)
					s.Owed[0].Effect = 8
					s.LastEffect = 12
				}), append(reviewerOwed(8), Effect{ID: 12, Kind: EffectMoot, Moot: core.Moot{Kind: "technical_read",
					Subject: "LEG-7/a/4/technical-read", Episode: 7, By: core.NoLongerWanted}})},
			},
		},
		{
			name:    "a review step of a role the deployment defines keeps its commit, of any spelling, before the task moves on",
			control: "the review step's commit is not kept; and the deployment role's commit is held to a head's spelling",
			start:   trReviewStep(false),
			steps: []step{
				{NewReport(200, trCriticReport("c0ffee")), trMovedOn(trReviewStep(false), trCriticReport("c0ffee"), keptOne),
					trTesterOwed("c0ffee", 1)},
			},
		},
		{
			name:    "a review completion without an entry is refused without writing the decision",
			control: "a missing report entry authorizes the default run",
			start:   trReviewStep(false),
			steps: []step{
				{NewReport(200, unserved), refused(trReviewStep(false), 1),
					[]Effect{refuse(1, 409, "HANDOFF_STALE_ENTRY", "this verdict is not of the review step's current run; nothing was recorded. "+StaleEntryInstruction)}},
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
			name: "a review step of a role the plan defines keeps each agent's newest review under the run's claim and entry",
			control: "the plan role's review replaces the row's history; and a role the plan defines keeps one commit as a " +
				"deployment's role does",
			start: secondAgent,
			steps: []step{
				{NewReport(200, secondReport), trMovedOn(secondAgent, secondReport, secondRow), trTesterOwed(trHeadTwo, 2)},
			},
		},
		{
			name:    "a review step of a role the plan defines keeps no commit that is not spelled as a head",
			control: "the plan role's commit is not held to a head's spelling",
			start:   trReviewStep(true),
			steps: []step{
				{NewReport(200, trCriticReport("c0ffee")), trMovedOn(trReviewStep(true), trCriticReport("c0ffee"), nonHead),
					trTesterOwed("c0ffee", 1)},
			},
		},
	}
}
