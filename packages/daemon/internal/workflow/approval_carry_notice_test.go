package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Sol's review of 1213cebb, its second P2 finding: the review app approved headOne on the task's own
// pull request and completed; the pull request is now at headTwo, and the approval's own read of that
// pair waits for Dispatch. Dispatch's answer decides nothing (its tries ran out), so the round is stuck
// on an approval of other code and the owner is told once, by that answer. A COMMENT the reviewer
// itself posts more than ten seconds after its completion is the reviewer's own answer: it decides
// nothing, and the owner is told once more that the round is still stuck, by the reviewer's review, as
// for every stuck round (TestDeferredTechnicalReviewWithNoMergeTellsTheArchitect pins that rule on an
// undecided round). A COMMENT of another account, or the reviewer's within ten seconds of its
// completion, is no answer of the reviewer's and tells no one again.
func TestTheReviewersOwnCommentAfterAnUndecidedAnswerIsItsAnswerAndTellsTheOwnerOnce(t *testing.T) {
	t.Parallel()
	completed := firstConflictRead
	for _, tc := range []struct {
		name    string
		comment intake.PullRequestReview
		want    []string
	}{
		{name: "the reviewer's own COMMENT after its completion: its answer, told once",
			comment: intake.PullRequestReview{ID: 2, Author: testReviewApp, Submitted: reviewerSubmitted(headTwo), SubmittedAt: completed.Add(4 * time.Minute)},
			want:    []string{byForward, byAnswer}},
		{name: "control: another account's COMMENT tells no one again",
			comment: intake.PullRequestReview{ID: 2, Author: "maintainer", AuthorCanWrite: true, SubmittedAt: completed.Add(4 * time.Minute)},
			want:    []string{byForward}},
		{name: "control: the reviewer's COMMENT within ten seconds of its completion tells no one again",
			comment: intake.PullRequestReview{ID: 2, Author: testReviewApp, Submitted: reviewerSubmitted(headTwo), SubmittedAt: completed.Add(5 * time.Second)},
			want:    []string{byForward}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{})
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			pr := recordedPR(t, pool, "LEGION-208")
			pending := record.ForwardMergeRead{ID: record.ApprovalReadPrefix + "read-1", Generation: 1, Task: plan.DefaultTask, Repo: pr.Repo,
				Number: pr.Number, BaseBranch: "main", From: headOne, Head: headTwo, Carry: true}
			pr.HeadSHA, pr.MergeState, pr.ForwardRead = headTwo, record.MergeStateClean, &record.ForwardRead{ForwardMergeRead: pending}
			seedPR(t, pool, pr)
			row := phaseRowOf(t, pool, claim.RoleReviewer)
			row.Claim, row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Summary, row.CompletedAt =
				reviewClaim, headOne, "rec-review", 1, "reviewed", completed
			row.Decision = &record.ReviewDecision{State: "approved", Head: headOne, ReviewID: 1,
				SubmittedOn: &record.StepPullRequest{Repo: pr.Repo, Number: pr.Number}}
			seedPhase(t, pool, row)

			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.ForwardMergeComputed{Issue: "LEGION-208", Read: pending,
				Answer: dispatch.ForwardMergeAnswer{From: headOne, To: headTwo, Reason: "Dispatch could not read the pair on its last try"}})
			told := reviewStuckNotices(t, pool)
			if len(told) != 1 || told[0].Summary != byForward {
				t.Fatalf("setup: review-stuck notices after Dispatch's undecided answer = %+v, want one, by %q", told, byForward)
			}

			comment := tc.comment
			comment.Repo, comment.Number, comment.State, comment.CommitID, comment.HeadSHA, comment.Body =
				pr.Repo, pr.Number, "commented", headTwo, headTwo, "Only main was merged in."
			applyRefusingNothing(t, pool, readsAfter(5*time.Minute), comment)
			var got []string
			for _, notice := range reviewStuckNotices(t, pool) {
				got = append(got, notice.Summary)
			}
			if len(got) != len(tc.want) || got[len(got)-1] != tc.want[len(tc.want)-1] {
				t.Errorf("review-stuck notices after the COMMENT, by = %q, want %q", got, tc.want)
			}
			if d := phaseRowOf(t, pool, claim.RoleReviewer).Decision; d == nil || d.State != "approved" || d.Head != headOne {
				t.Errorf("the round's decision after the COMMENT = %+v, want the approval of headOne kept: a COMMENT decides nothing", d)
			}
		})
	}
}

// Sol's review of 1213cebb, its first P2 finding: a task runs its tester and its reviewer together (a
// join). The review app approved headOne on the task's own pull request and completed, a merge of main
// moved the pull request to headTwo, and Dispatch's answer for that pair decides nothing while the
// tester still works. This release refuses every join (plan/validate_steps.go, pinned by
// TestAJoinIsRefusedUntilJoinsAreEnabled), so no task reaches that state. These rows pin what the join
// reads, through the joined reviewer's step as settleJoin builds it. While the approval's read waits
// for Dispatch, the step waits at headTwo and is not stale, so nothing runs again. Once the answer
// decides nothing, the round no longer waits and sets the reviewer's report aside: the step is stale,
// and when every step of the join has reported, the join runs the reviewer again on headTwo instead of
// telling the owner that the round is stuck.
func TestAJoinedReviewersApprovalThatDispatchCannotCarryRunsTheReviewerAgainAtTheJoin(t *testing.T) {
	t.Parallel()
	pending := record.ForwardMergeRead{ID: record.ApprovalReadPrefix + "read-1", Task: "a", Repo: "sjawhar/legion", Number: 42,
		BaseBranch: "main", From: headOne, Head: headTwo, Carry: true}
	undecided := dispatch.ForwardMergeAnswer{From: headOne, To: headTwo, Reason: "Dispatch could not read the pair on its last try"}
	row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, HandoffCommit: headOne,
		Decision: &record.ReviewDecision{State: "approved", Head: headOne, SubmittedOn: &record.StepPullRequest{Repo: "sjawhar/legion", Number: 42}}}
	for _, tc := range []struct {
		name   string
		answer *dispatch.ForwardMergeAnswer
		stale  bool
	}{
		{name: "control: the approval's read waits for Dispatch, and the reviewer's step waits at headTwo"},
		{name: "Dispatch's answer decides nothing, and the join runs the reviewer again", answer: &undecided, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			engine := testEngine(config.DesignGateRootIssues, nil)
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Task: "a", Repo: "sjawhar/legion", Number: 42,
				Base: "main", HeadSHA: headTwo, MergeState: record.MergeStateClean,
				ForwardRead: &record.ForwardRead{ForwardMergeRead: pending, Answer: tc.answer}}
			r := engine.reviewRound(phase.Reviewing, row, roundPulls{own: &pr})
			step := joinedStep{place: 3, row: row, told: headOne}.reviewed(r, &pr)
			if stale := step.staleAt(&pr); stale != tc.stale {
				t.Fatalf("the joined reviewer's step %+v of the round %+v must run again: %t, want %t", step, r, stale, tc.stale)
			}
			if tc.stale && (step.waiting || r.outcome != roundStuck || r.cause != stuckApprovedOtherCode) {
				t.Errorf("after Dispatch's undecided answer the round is %+v and the step waits: %t; want the round stuck on an approval of other code and the step not waiting", r, step.waiting)
			}
			if !tc.stale && (!step.waiting || !step.passed() || step.head() != headTwo) {
				t.Errorf("while the read waits, the step %+v waits: %t, counts as passed: %t, reads at %s; want it waiting, counted as passed, at %s",
					step, step.waiting, step.passed(), step.head(), headTwo)
			}
		})
	}
}
