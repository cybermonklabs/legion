package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// On a plan that does not attest, the default task stands in reviewing. It passed at headOne, its
// reviewer completed at headOne, and its pull request has since moved to headTwo. The base of its
// branch holds headOne: its work is on main, so the reviewer's report alone decides its step
// (githubDecides). A maintainer requests changes at headTwo: the request is told and decides
// nothing, and the report passes the step. The admission binding the pass writes is of the effective
// review approval, the report's, at the head the report decides at (reportedReviewHead): headOne,
// never the head of the request beside it. Where the report is a fail, the fail of work on main
// stands and the step moves on as after a pass (settleByReport), but nothing approved it: no
// binding is written. The control keeps the work off main: GitHub decides, and the review App's
// approval of headTwo passes the step and binds headTwo.
//
// The fault it catches is a report-decided move whose binding is derived from GitHub's decision on
// the row, here a request for changes, or from the move's trigger, here a failed report's.
func TestAReportDecidedPassBindsTheSlotAtTheReportsHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		onBase  bool
		verdict string
	}{
		{name: "its passed head on the base", onBase: true, verdict: "pass"},
		{name: "a failed report on the base moves on unbound", onBase: true, verdict: "fail"},
		{name: "control: no answer of the read of the base", verdict: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			onBase := tc.onBase
			pool := migratedPool(t)
			engine := workBackEngine()
			seedWorkBackIssue(t, pool, headOne)
			standsIn(t, pool, phase.Reviewing, "needs_review")
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: headTwo, CheckedHead: headTwo, Failing: []string{}, Cancelled: []string{},
				CheckRuns: []record.AttemptRun{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, HandoffCommit: headOne,
				HandoffRecord: "review-1", HandoffVersion: 1, Verdict: tc.verdict, Summary: "reviewed", CompletedAt: stepClock})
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
			fact := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "changes_requested", CommitID: headTwo, HeadSHA: headTwo,
				Author: "maintainer", AuthorCanWrite: true, Body: "change this"}
			want := headOne
			if !onBase {
				fact = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo, HeadSHA: headTwo,
					Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headTwo)}
				want = headTwo
			}
			applyRefusingNothing(t, pool, engine, fact)
			if got := issuePhase(t, pool); got != phase.Accepting {
				t.Fatalf("after the review the issue is in %s, want accepting", got)
			}
			binding := issueOf(t, pool, engine, "LEGION-208").LiveSlotBinding()
			if tc.verdict == "fail" {
				if binding != nil {
					t.Fatalf("after the failed report moved the step on, the admission binding = %+v, want none: nothing approved it", binding)
				}
				return
			}
			if binding == nil || binding.Head != want {
				t.Fatalf("the admission binding = %+v, want one at %s: the effective review approval's head", binding, want)
			}
		})
	}
}
