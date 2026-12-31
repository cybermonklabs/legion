package daemon

import (
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
