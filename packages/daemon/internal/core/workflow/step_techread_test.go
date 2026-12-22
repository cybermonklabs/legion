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
	// waiting is trConflicting once the reviewer's completion at 200 deferred the round's stuck notice
	// to GitHub's merge state (the first case), and expiry the expiry of that wait the engine's timer
	// hands the core: the task, and the pull request at the head the wait is of.
	waiting := with(trReviewed(trConflicting(), 3), func(s *State) { s.Rows[3].Decision.Deferred = trDeferred() })
	expiry := func(s State) Event {
		return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: s.PullRequest, Cause: CauseDeferredReviewExpired})
	}
	ended := func(s State) State { return with(s, func(s *State) { s.Rows[3].Decision.Deferred = DeferredStuck{} }) }
	expiredStuck := with(waiting, func(s *State) {
		s.Rows[3].Decision = ReviewDecision{Stuck: []string{"undecided@h2"}} // told once per head and cause (S3, N2)
		s.LastEffect = 4
	})
	waitEnded := trReviewed(trConflicting(), 3)
	waitElsewhere := with(waiting, func(s *State) { s.Rows[3].Decision.Deferred.Head = "h1" })
	waitOwed := with(waiting, func(s *State) {
		s.PullRequest.MergeForward = MergeForward{Head: "h2", Role: Implementer, Phase: Reviewing}
	})
	waitOffRound := with(waiting, func(s *State) { s.Tasks[0].At = 3 })
	waitLingers := with(waiting, func(s *State) { s.Lingers = true })

	return []sequence{
		{
			name: "a reviewer's completion at the confirmed conflicting head with no decision defers the stuck notice to a merge-state read",
			control: "the deferred read is never owed (technicalReadOwed answers false); and the read effect is not emitted; " +
				"and the deferral names no handoff version",
			start: trConflicting(),
			steps: []step{
				// The round waits on GitHub's merge state, so it asks no round effect, only the read
				// (INFRA-6532 R7, revised 2026-12-19).
				{NewReport(200, reviewerReport()), with(trReviewed(trConflicting(), 3), func(s *State) {
					s.Rows[3].Decision.Deferred = trDeferred()
				}), []Effect{closeStep(2, reviewerSubject, 1, core.Advanced), trRead(3)}},
			},
		},
		{
			name: "the expiry of the wait the reviewer's row holds ends it and tells the owner the round is stuck, once",
			control: "the expiry leaves the wait for the engine to clear before the core reads it, so the core reads the round " +
				"deferred and tells nobody; and a second expiry of the ended wait tells again",
			start: waiting,
			steps: []step{
				{expiry(waiting), expiredStuck, []Effect{{ID: 4, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeReviewStuck,
					Task: "a", Place: 4, Summary: byDeferredReviewExpired, Why: trUndecided, Topic: reviewerTopic}}}},
				{expiry(expiredStuck), expiredStuck, nil},
			},
		},
		{
			name:    "an expiry of a wait the reviewer's row no longer holds decides nothing",
			control: "the expiry tells the round stuck without matching the wait it names (deferredFor)",
			start:   waitEnded,
			steps:   []step{{expiry(waitEnded), waitEnded, nil}},
		},
		{
			name:    "an expiry of the wait at the pull request's head leaves a wait of another head and tells nobody",
			control: "the expiry drops and tells a wait it does not name (deferredFor)",
			start:   waitElsewhere,
			steps:   []step{{expiry(waitElsewhere), waitElsewhere, nil}},
		},
		{
			name:    "the expiry of a wait whose conflicting head is owed a merge forward ends it and tells nobody",
			control: "the expiry leaves the wait; and an owed merge forward does not take the expired notice's place",
			start:   waitOwed,
			steps:   []step{{expiry(waitOwed), ended(waitOwed), nil}},
		},
		{
			name:    "the expiry of a wait whose task's round does not stand ends it and tells nobody",
			control: "the expiry keeps a wait that its spent key cannot reach again; or tells a round that does not stand",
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
