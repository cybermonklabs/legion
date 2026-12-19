package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A. A maintainer requests changes on C's pull request while A's own pull request is open,
// so A is returned. Then A's own pull request merges, and then C's reviewer reports, late: the review
// already returned A. Main takes such a report and keeps no evidence of it
// (workflow/attestation.go:43-45 at 689380f4), so its failure of A is no failure of main to refuse.
// LEGION decided on 2026-12-18 17:14Z that #10082 takes it as main does: row 7 refuses a current
// report whose failure names only merged work, never a late one.
//
// The control is the same late report with A's pull request still open, which is taken either way.
// A current report of a failure of merged work stays refused FAILED_INPUTS_ON_MAIN
// (TestARejectedReviewOfMergedWorkIsTheFailureOfMain).
//
// The fault it catches is row 7's refusal reaching a late report (ClassifyC's row 5a.1: 409
// FAILED_INPUTS_ON_MAIN "task c fails only implementation inputs [a]" on 104a8d82 and 5c204dbd).
func TestALateReportOfAFailureOfMergedWorkIsTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "a merged after its return", merged: true},
		{name: "control: a still open", merged: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			pr := f.pulls["c"]
			mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
				State: "changes_requested", CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
			if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].Counts.Pass != 1 || tasks["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("the rejection did not return A once and hold C's wait: %+v", tasks)
			}
			if tc.merged {
				a := f.pulls["a"]
				a.State = record.PullRequestMerged
				seedPR(t, f.pool, a)
			}
			result := f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report")
			if result.Refusal != nil || result.Unspent || result.Duplicate {
				t.Fatalf("C's reviewer's late report = %+v (refusal %+v), want it taken", result, result.Refusal)
			}
		})
	}
}
