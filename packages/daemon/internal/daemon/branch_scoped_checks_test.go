package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestACheckThatNamesNoBranchIsReadAtItsOwnPullRequestAtClose(t *testing.T) {
	t.Parallel()
	const wholeCheck = "c-whole"
	const partCheck = "c-part"
	verification := "# Verification\n\n:::check{#" + partCheck +
		` when="before_merge" branches="` + claim.IssueBranch(doneByChecksIssue) + `" run="Check the part."}` +
		"\nThe part works.\n:::\n\n:::check{#" + wholeCheck +
		` when="before_merge" run="Check the whole change."}` + "\nThe whole change works.\n:::\n"

	for _, tc := range []struct {
		name       string
		resultHead string
		wantWhole  record.CheckState
	}{
		{name: "pass_on_the_wrong_pull_request_holds_close", resultHead: stepRecordsHead, wantWhole: record.CheckStateNoResult},
		{name: "each_pass_on_its_own_pull_request_closes", resultHead: doneByChecksSecondHead, wantWhole: record.CheckStatePass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDoneByChecksRigWith(t, doneByChecksOptions{
				issues:              []doneByChecksIssueSpec{{title: doneByChecksTitle, verification: verification, number: doneByChecksPull, head: stepRecordsHead}},
				seedStagedDocuments: true,
			})
			r.readAfterDispatchMerge = true
			r.walkToReview(stepRecordsHead)
			r.awaitResultFact(r.recordCheck(partCheck, "pass", stepRecordsHead))
			r.walkReviewToMerging(doneByChecksPull, stepRecordsHead)

			r.standIn.openOn(doneByChecksSecondPull, "work/other", doneByChecksSecondHead, "main")
			r.linkTo(liveRepo, doneByChecksSecondPull)
			r.awaitProcessed("github", r.publishPull(doneByChecksSecondPull, "opened"))
			r.awaitResultFact(r.recordCheck(wholeCheck, "pass", tc.resultHead))
			r.standIn.merge(doneByChecksSecondPull, doneByChecksSecondMerge)
			r.awaitProcessed("github", r.publishPull(doneByChecksSecondPull, "closed"))
			r.awaitDispatchMerge(doneByChecksSecondPull, doneByChecksSecondMerge)
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the other pull request's merge in the daemon's set", func() bool {
				return r.pullState(liveRepo, doneByChecksSecondPull) == "merged"
			})
			r.stands("only the other pull request has merged", phase.Merging)
			merged := r.mergeOf(r.key, doneByChecksPull, doneByChecksMergeCommit)
			r.awaitCloseReadApplied(r.key, "both applicable pull request heads", merged, func(read doneByChecksRead) error {
				if err := scopedReadState(partCheck, record.CheckStatePass, liveRepo, stepRecordsHead)(read); err != nil {
					return err
				}
				return scopedReadState(wholeCheck, tc.wantWhole, liveRepo, doneByChecksSecondHead)(read)
			})
			if tc.wantWhole == record.CheckStateNoResult {
				r.awaitIssue(r.key, "the unnamed check has no pass at its own head", func(issue api.Issue) error {
					wait := issue.CloseWait
					if issue.Phase != phase.Verifying || wait == nil || wait.Unread != nil || len(wait.Checks) != 1 {
						return fmt.Errorf("phase = %s, close wait = %+v; want verifying with one decided check holding close", issue.Phase, wait)
					}
					check := wait.Checks[0]
					if check.ID != wholeCheck || check.Reason != dispatch.PassStandsReasonNoResult {
						return fmt.Errorf("close waits for %+v, want %s with no result", check, wholeCheck)
					}
					return nil
				})
				requireScopedCloseHeld(t, r, "a whole-change pass at the part's head")
				return
			}
			r.awaitIssue(r.key, "both checks passed at their applicable pull request heads", inPhase(phase.Done))
		})
	}
}
