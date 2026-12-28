package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestAnIssueWhosePullRequestMergedBeforeItsRunWaitsInVerifyingOnACompleteMergeSnapshot(t *testing.T) {
	t.Parallel()
	t.Run("the merged row names its base", func(t *testing.T) {
		t.Parallel()
		r, entered := mergedBeforeItsRunToVerifying(t, "main")
		if err := mergedBeforeItsRunSnapshot(r, r.issueRow(r.key).Merge); err != nil {
			t.Errorf("%s's merge snapshot after its entry into verifying: %v", r.key, err)
		}
		readsItsMergeAndOpensItsProductionCheck(r, entered)
	})
	t.Run("the merged row names no base, which GitHub answers", func(t *testing.T) {
		t.Parallel()
		r, entered := mergedBeforeItsRunToVerifying(t, "")
		var merge record.Merge
		waitRead(r.stepRecordsRig, "the complete merge snapshot of "+r.key, "the daemon's store", 100*time.Millisecond,
			func() (record.Merge, error) { return r.issueRow(r.key).Merge, nil },
			func(got record.Merge) error {
				merge = got
				return mergedBeforeItsRunSnapshot(r, got)
			})
		t.Logf("%s's merge snapshot names base %s once the close read has run: %+v", r.key, merge.Base, merge)
		readsItsMergeAndOpensItsProductionCheck(r, entered)
	})
}

func mergedBeforeItsRunToVerifying(t *testing.T, base string) (*doneByChecksRig, time.Time) {
	t.Helper()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{production: claim.RoleTester, issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksBothChecks, number: doneByChecksPull, head: stepRecordsHead,
			mergedAs: doneByChecksMergeCommit, mergedBase: base},
	}})
	key := r.key
	if merge := r.issueRow(key).Merge; merge.Merged() {
		t.Fatalf("%s's merge snapshot after the boot is %+v, want none: the release before recorded the merge on the pull request's row alone", key, merge)
	}
	r.mergeFact(doneByChecksPull)
	if merge := r.issueRow(key).Merge; merge.Merged() {
		t.Fatalf("%s's merge snapshot after GitHub's closed of #%d applied is %+v, want none: the merged handler finds the row merged and changes nothing",
			key, doneByChecksPull, merge)
	}
	t.Logf("%s holds no merge snapshot after the boot and after GitHub's closed of #%d applied", key, doneByChecksPull)
	r.awaitAttribution()

	r.walkToReview(stepRecordsHead)
	r.recordCheck(doneByChecksBeforeCheck, "pass", stepRecordsHead)
	r.walkReviewMerged(stepRecordsHead)
	entered := time.Now()
	r.walk("the architect's sign-off", func() {
		if into := r.signOff(key); into != phase.Verifying {
			t.Fatalf("the architect's sign-off of %s moved it into %s, want verifying: the move into merging takes the merge GitHub made before the run", key, into)
		}
	})
	r.walk("the retro beside the merge at "+stepRecordsHead, func() {
		r.stepOn(claim.RoleImplementer, "", r.retroAt(stepRecordsHead), phase.Verifying)
	})
	r.awaitIssue(key, "the end of its retro", func(issue api.Issue) error {
		switch {
		case issue.Phase != phase.Verifying || issue.Status != "in_progress":
			return fmt.Errorf("it stands in %s with status %s, want verifying with status in_progress", issue.Phase, issue.Status)
		case issue.Slot != nil:
			return fmt.Errorf("it holds a slot %+v, want none in verifying", *issue.Slot)
		}
		return nil
	})
	merger := r.token(claim.RoleMerger)
	if slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == merger
	}) {
		t.Errorf("the daemon launched %s: the move into merging took the merge GitHub made before the run, which leaves no merger to start", merger)
	}
	return r, entered
}

func mergedBeforeItsRunSnapshot(r *doneByChecksRig, merge record.Merge) error {
	want := record.Merge{Number: doneByChecksPull, Head: stepRecordsHead, SHA: doneByChecksMergeCommit, Base: "main", Repo: liveRepo}
	pull, _ := r.standIn.pullRequest(doneByChecksPull)
	got := merge
	got.HeadConfirmed, got.MergedAt = false, time.Time{}
	if got != want || merge.MergedAt.Sub(pull.mergedAt).Abs() >= time.Microsecond {
		return fmt.Errorf("it is %+v, want %+v merged at %s", merge, want, pull.mergedAt.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

func readsItsMergeAndOpensItsProductionCheck(r *doneByChecksRig, entered time.Time) {
	t := r.t
	t.Helper()
	key := r.key
	r.awaitCloseRead(key, "the entry into verifying", entered, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	if merge := r.issueRow(key).Merge; !merge.HeadConfirmed {
		t.Fatalf("%s's merge snapshot after the close read = %+v, want GitHub's confirmed final head", key, merge)
	}
	r.awaitCloseWaitDocument(key, "the first read after the entry", doneByChecksMergeCommit)
	tester := r.worker(claim.RoleTester)
	r.lookOf(tester, 1, stepRecordsWait)
	tester.endTurn()
	r.awaitIssue(key, "look 1 open with no report", func(issue api.Issue) error {
		production := productionOf(issue)
		if production == nil || production.State != record.ProductionOpen || production.Generation != 1 || production.Merge != doneByChecksMergeCommit {
			return fmt.Errorf("its production term is %+v, want open at generation 1 and merge %s", production, doneByChecksMergeCommit)
		}
		return nil
	})
	if check := readProductionCheck(t, r.st.Pool(), r.records, key); check.Generation != 1 || check.MergeSHA != doneByChecksMergeCommit || check.Looks != 1 || !check.LookOpen {
		t.Fatalf("%s's production check after its look's turn is %+v, want look 1 open at generation 1 at %s", key, check, doneByChecksMergeCommit)
	}
	r.standIn.logRequests()
}
