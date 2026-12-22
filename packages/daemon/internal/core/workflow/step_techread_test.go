package workflow

import (
	"reflect"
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

// The commit a plan review step's task names is read back through reviewround.Split, which takes only
// what reviewround.IsHead takes, so the core keeps a commit by that one spelling.
func TestIsHeadIsReviewroundsSpelling(t *testing.T) {
	t.Parallel()
	for _, commit := range []string{"", "c0ffee", trHeadOne, strings.Repeat("a", 39), strings.Repeat("a", 41),
		strings.Repeat("A", 40), strings.Repeat("g", 40), "0123456789abcdef0123456789abcdef01234567"} {
		if got, want := isHead(commit), reviewround.IsHead(commit); got != want {
			t.Errorf("isHead(%q) = %v, reviewround.IsHead says %v", commit, got, want)
		}
	}
}

// trPullRequest is task a's open pull request, whose head h2 the record holds as a confirmed conflict.
func trPullRequest() PullRequest {
	return PullRequest{State: PullRequestOpen, Head: "h2", Repo: trRepo, Number: 42, ConflictingHead: "h2"}
}

// trConflicting is task a at reviewing with no decision on the reviewer's row, at a confirmed
// conflict, the reviewer's task of its first entry still owed.
func trConflicting() State {
	return with(atReviewing("", ""), func(s *State) {
		s.PullRequest = trPullRequest()
		s.Owed = []Owed{{Effect: 1, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 1}}
		s.LastEffect = 1
	})
}

// trReviewed is trConflicting once the reviewer's completion at 200 is taken and its wait closed.
func trReviewed(start State, last core.EffectID) State {
	return with(start, func(s *State) {
		s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
		s.Rows[3] = reviewedRow("", "")
		s.MovedAt = 200
		s.Owed = nil
		s.LastEffect = last
	})
}

func trDeferred() DeferredStuck {
	return DeferredStuck{Repo: trRepo, Number: 42, Head: "h2", Record: "rec-review", Version: 1}
}

// trDeferredReview is trConflicting once the reviewer's completion at 200 deferred its stuck notice to
// a merge-state read of h2, whose obligation is episode 3.
func trDeferredReview() State {
	return with(trReviewed(trConflicting(), 4), func(s *State) {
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

// trUndecided is why task a's round on trPullRequest stands stuck with no decision of the reviewer's.
const trUndecided = "the reviewer completed its round on pull request acme/widgets#42 with no review that decides it: only an APPROVE of head h2" +
	undecidedSuffix

// trReviewStep is task r of LEG-7 at its second place, a step of role critic whose run kept the type
// review, the critic's first entry given there.
func trReviewStep(plan bool) State {
	return with(atTesting(), func(s *State) {
		s.Tasks = []Task{{ID: "r", At: 2, State: TaskRunning, Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: StepPhase, Role: trCritic, Claim: trClaim},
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

// trMovedOn is start once the critic's pass at 200 is taken with row as the critic's row: task r
// moved on to its testing step, the tester's first entry owed, the critic's step ended.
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

// trTesterOwed is the tester's task of task r owed after the critic's pass at commit, carrying its
// report, then the owner told the critic's step finished and the critic's run of entry ended.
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
	mergeOwed := with(trConflicting(), func(s *State) {
		s.PullRequest.MergeForward = MergeForward{Head: "h2", Role: Implementer, Phase: Reviewing}
	})
	outside := with(trConflicting(), func(s *State) { s.OutOfWorkflow = true })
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
	untyped := with(trReviewStep(false), func(s *State) { s.Runs[1].ReviewType = false })
	// secondAgent is task r at the critic's second entry, on another agent's claim than the first's: the
	// entry gave the row the entering agent's own newest review for its commit, and it has none.
	secondAgent := with(trReviewStep(true), func(s *State) {
		s.Runs = []Run{s.Runs[0], {Task: "r", Place: 2, Role: trCritic, Claim: trClaim2, Entry: 1, Given: true, ReviewType: true},
			{Task: "r", Place: 2, Role: trCritic, Claim: trClaim, Entry: 2, Given: true, ReviewType: true}}
		s.Rows = append(s.Rows, Row{Task: "r", Place: 2, Role: trCritic, Claim: trClaim2,
			Reviews: []ReviewRead{{Claim: trClaim2, Head: trHeadOne, Entry: 1}}})
	})
	secondReport := trCriticReport(trHeadTwo)
	secondReport.Entry = 2
	secondRow := trCriticRow(trHeadTwo)
	secondRow.ReviewedHead = trHeadTwo
	secondRow.Reviews = []ReviewRead{{Claim: trClaim, Head: trHeadTwo, Entry: 2}, {Claim: trClaim2, Head: trHeadOne, Entry: 1}}
	keptOne := trCriticRow("c0ffee")
	keptOne.ReviewedHead = "c0ffee"

	return []sequence{
		{
			name: "a reviewer's completion at the confirmed conflicting head with no decision defers the stuck notice to a merge-state read, " +
				"and GitHub's mergeable answer for that head closes the read and tells the notice",
			control: "the deferred read is never owed (technicalReadOwed answers false); and the read effect is not emitted; " +
				"and the deferral names no handoff version; and the answer closes no technical read, or closes it twice",
			start: trConflicting(),
			steps: []step{
				// The round waits on GitHub, so it opens the read's obligation, not a round.
				{NewReport(200, reviewerReport()), trDeferredReview(), []Effect{closeStep(2, reviewerSubject, 1, core.Advanced),
					{ID: 3, Kind: EffectOpen, Open: core.Open{Kind: "technical_read", Subject: "LEG-7/a/4/technical-read",
						Episode: 3, Owner: owner, WorkLimit: "technical_read"}}, trRead(4)}},
				// GitHub's answer ends the deferred read (answerTechnicalRead): its episode closes answered,
				// and the round, which no review decides, is told stuck. It opens no round obligation: the
				// read's answer tells what the deferral held back, as main's engine did (finishDeferredReview
				// clears the deferred read and tells review-stuck) and as the read's work point does.
				{NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: trMergeable(), Cause: CauseMergeState}),
					with(trDeferredReview(), func(s *State) {
						s.PullRequest = trMergeable()
						s.Rows[3].Decision.Deferred = DeferredStuck{}
						s.Rows[3].Decision.Stuck = []string{"undecided@h2"}
						s.LastEffect = 6
					}),
					[]Effect{
						{ID: 5, Kind: EffectClose, Close: core.Close{Kind: "technical_read", Subject: "LEG-7/a/4/technical-read",
							Episode: 3, Outcome: core.Answered}},
						{ID: 6, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeReviewStuck, Task: "a", Place: 4,
							Summary: summaryOf(CauseMergeState), Why: trUndecided, Topic: reviewerTopic}},
					}},
			},
		},
		{
			name:    "a technical read and a stale point's withdrawal precede the answered round close",
			control: "the deferred report skips the prior round's close, or the close precedes other effects",
			start:   roundOpen,
			steps: []step{
				{NewReport(200, reviewerReport()), with(trReviewed(roundOpen, 8), func(s *State) {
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
			name:    "a merge forward owed for the conflicting head owes no read",
			control: "technicalReadOwed reads no merge forward",
			start:   mergeOwed,
			steps: []step{
				{NewReport(200, reviewerReport()), rounded(trReviewed(mergeOwed, 3), "a", 3), []Effect{closeStep(2, reviewerSubject, 1, core.Advanced), roundAsked(3, "a")}},
			},
		},
		{
			name:    "an issue out of the workflow owes no read and its round is told stuck",
			control: "technicalReadOwed reads no OutOfWorkflow",
			start:   outside,
			steps: []step{
				{NewReport(200, reviewerReport()), rounded(with(trReviewed(outside, 4), func(s *State) {
					s.Rows[3].Decision.Stuck = []string{"undecided@h2"} // told once per head and cause (S3, N2)
				}), "a", 4), []Effect{
					closeStep(2, reviewerSubject, 1, core.Advanced),
					stuckNotice(3, trUndecided, reviewerTopic),
					roundAsked(4, "a"),
				}},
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
			name:    "a review step's completion of no entry keeps no commit",
			control: "the completion's entry is not compared with the run's",
			start:   trReviewStep(false),
			steps: []step{
				{NewReport(200, unserved), trMovedOn(trReviewStep(false), unserved, trCriticRow("c0ffee")), trTesterOwed("c0ffee", 1)},
			},
		},
		{
			name:    "a review step's run whose given task was emptied keeps no commit",
			control: "the run's given task is not read",
			start:   emptied,
			steps: []step{
				{NewReport(200, trCriticReport("c0ffee")), trMovedOn(emptied, trCriticReport("c0ffee"), trCriticRow("c0ffee")),
					trTesterOwed("c0ffee", 1)},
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
				{NewReport(200, trCriticReport("c0ffee")), trMovedOn(trReviewStep(true), trCriticReport("c0ffee"), trCriticRow("c0ffee")),
					trTesterOwed("c0ffee", 1)},
			},
		},
	}
}
