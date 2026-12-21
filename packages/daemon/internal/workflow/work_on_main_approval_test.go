package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// On a plan that does not attest, the default task stands in reviewing. It passed at its pull
// request's head, which stays open, and the base of its branch holds that head: its work is already
// on main (R7), by the way that names no merge of its own pull request. Its reviewer has not
// completed. The review App approves the head for the reviewer, at a merge state GitHub would merge
// from. No review on GitHub decides a step of work on main: the report of its agent alone does
// (INFRA-3570 spec v135, "A review round"; the workflow core's githubDecides, which the engine's
// settleReview reads as githubDecides), so the approval passes nothing before the reviewer's
// completion, as the core's settle waits for the report (core/workflow's settleAttestations). The
// issue stays in reviewing and tells no one, and the reviewer's completion then moves it on to
// accepting. The control has no answer of the read of the base: the work is not on main, GitHub
// decides the step, and the approval moves the issue to accepting.
//
// The fault it catches is settleReview's approval read whatever holds the work, which passes work on
// main on GitHub's approval before its reviewer reported.
func TestAnApprovalOfWorkOnMainPassesNoReviewBeforeTheReviewersCompletion(t *testing.T) {
	t.Parallel()
	for _, onBase := range []bool{true, false} {
		name := "its passed head on the base"
		if !onBase {
			name = "control: no answer of the read of the base"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := workBackEngine()
			seedWorkBackIssue(t, pool, headOne)
			standsIn(t, pool, phase.Reviewing, "needs_review")
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}, Cancelled: []string{},
				CheckRuns: []record.AttemptRun{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim})
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				generation, task, err := countedTask(ctx, tx, "LEGION-208")
				if err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, "LEGION-208", generation, task, headOne); err != nil || !onBase {
					return err
				}
				wrote, err := records.SetPassedHeadOnBase(ctx, tx, "LEGION-208", generation, task, headOne)
				if err == nil && !wrote {
					t.Fatalf("the base ancestry of %s at %s was not recorded", task, headOne)
				}
				return err
			})
			applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved",
				CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
			got := issuePhase(t, pool)
			if !onBase {
				if got != phase.Accepting {
					t.Fatalf("with the work not on main, after the review App's approval the issue is in %s, want accepting: GitHub decides the step", got)
				}
				return
			}
			if notices := noticeKinds(t, pool, "LEGION-208"); got != phase.Reviewing || len(notices) != 0 {
				t.Fatalf("with the passed head on the base, after the review App's approval before the reviewer's completion the issue is in %s, "+
					"notices %v; want it in reviewing, no one told: no review on GitHub decides a step of work on main", got, notices)
			}
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer,
				Claim: reviewClaim, Summary: "reviewed", Verdict: "pass", HandoffRecord: "review-1", HandoffVersion: 1})
			if got := issuePhase(t, pool); got != phase.Accepting {
				t.Fatalf("after the reviewer's completion the issue is in %s, want accepting: its report decides the step", got)
			}
		})
	}
}
