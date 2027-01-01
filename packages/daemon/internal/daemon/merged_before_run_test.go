package daemon

import (
	"fmt"
	"time"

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
