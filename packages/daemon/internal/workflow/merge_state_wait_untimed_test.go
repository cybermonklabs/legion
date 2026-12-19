package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A review round that waits on GitHub's answer about merging its head has no time limit in the
// engine: nothing the engine does tells the architect or the reviewer, or ends the wait, because
// time passed. By the owner's decision such a wait is the controller's to read from its hourly
// list (dispatch://INFRA-3570/ask/d5dc55fd-17f2-4dea-82fb-7a42afd35a1e). GitHub's answer, when it
// comes, still decides the round. Two waits had a limit of thirty minutes before: an approval
// whose head GitHub answered `mergeable` null, told once the first null read
// was that old by the clock at any fact that asked the round again; and a reviewer's completion
// with no decision at a conflicting head, whose undecided-round notice the entry sweep sent once
// the completion was that old. Each is held a day here, past any such limit, with a fact that asks
// the round again (a person's comment) or the entry sweep, and then GitHub answers.
//
// The faults it catches are a clock bound left in classify.MergeOutcomeOf's null-mergeable rule
// (its control: main before this change, which tells the round at the comment with a reason naming
// the one null read), and an entry sweep that still expires a technical review's deferred notice
// (its control: main before this change, which sends the notice "the wait for a merge-state answer
// expired" at the sweep and clears the wait).
func TestARoundWaitingOnGitHubIsNeitherToldNorEndedByTime(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour

	t.Run("an approval of a head GitHub answered mergeable null once", func(t *testing.T) {
		pool := migratedPool(t)
		seedMergeStateRound(t, pool, record.MergeStateUnread)
		github := newGitHubFake(t, pool, testEngine(config.DesignGateRootIssues, nil), record.MergeStateBlocked)
		github.mergeable, github.checks = record.MergeabilityUnknown, record.HeadChecksUnread
		github.apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
			HeadSHA: headOne, Author: testReviewApp, Body: reviewBody("ship it", headOne)})
		waits(t, pool, "GitHub has not said the head merges, on a first read")
		if pr := recordedPR(t, pool, "LEGION-208"); pr.NullMergeableReads != 1 {
			t.Fatalf("the record holds %d null reads of the head, want the one the approval's read made", pr.NullMergeableReads)
		}

		// A day on, a person's comment asks the round again, with no answer of GitHub's beside it.
		github.at = github.at.Add(day)
		clockReads(github.engine, github.at)
		if result := applyFacts(t, pool, github.engine)("comment", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42,
			State: "commented", CommitID: headOne, HeadSHA: headOne, Author: "octocat", Body: "any news?",
			SubmittedAt: github.at}); result.Refusal != nil {
			t.Fatalf("the comment was refused: %+v", result.Refusal)
		}
		waits(t, pool, "a day passed since GitHub's one null read, and time tells nobody")
		if stuck := stuckRoleMessages(t, pool); len(stuck) != 0 {
			t.Fatalf("the reviewer was told %+v, want nothing: time tells nobody", stuck)
		}

		// GitHub's answer comes, and it decides the round.
		github.mergeable, github.checks = record.MergeabilityMergeable, record.HeadChecksConcluded
		github.read()
		standsUntold(t, pool, phase.Accepting, "GitHub answered the head MERGEABLE with every check of it concluded")
	})

	t.Run("a technical review's notice deferred to GitHub's answer", func(t *testing.T) {
		const key = "LEGION-208"
		pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{ConflictingHead: conflictHead})
		engine := readsAfter(time.Minute)
		engine.cfg.ReadMergeState = func(PullRequestKey) {}
		applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
			Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "technical review finished", Commit: conflictHead,
			HandoffRecord: "review-1", HandoffVersion: 1})
		deferred := reviewerDecision(t, pool)
		if deferred == nil || deferred.DeferredStuck == nil {
			t.Fatalf("the technical review deferred no notice: %+v", deferred)
		}

		// A day on, the entry sweep runs, and GitHub has answered nothing.
		applyRefusingNothing(t, pool, readsAfter(day), intake.EntrySweep{})
		if told := reviewStuckNotices(t, pool); len(told) != 0 {
			t.Fatalf("the sweep a day on told %+v, want nothing: time tells nobody", told)
		}
		if got := reviewerDecision(t, pool); got == nil || got.DeferredStuck == nil || *got.DeferredStuck != *deferred.DeferredStuck {
			t.Fatalf("the sweep a day on left the decision %+v, want the deferred notice %+v still waiting", got, deferred.DeferredStuck)
		}

		// GitHub's answer comes, and it sends the deferred notice.
		cleared := conflictingRead(nil)
		cleared.Mergeable, cleared.MergeState = record.MergeabilityMergeable, record.MergeStateClean
		applyRefusingNothing(t, pool, readsAfter(day+time.Minute), cleared)
		told := reviewStuckNotices(t, pool)
		if len(told) != 1 || told[0].Summary != byMergeState || !strings.Contains(told[0].Reason, "no review that decides it") {
			t.Fatalf("after GitHub's answer the notices are %+v, want one undecided-round notice by %q", told, byMergeState)
		}
		if got := reviewerDecision(t, pool); got != nil && got.DeferredStuck != nil {
			t.Fatalf("GitHub's answer left the deferred notice %+v waiting", got.DeferredStuck)
		}
		if got := issuePhase(t, pool); got != phase.Reviewing {
			t.Fatalf("%s is in %s, want reviewing: the round is undecided", key, got)
		}
	})
}
