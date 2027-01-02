//go:build e2e

package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *heldMergeCloseLive) requireFoldCleanupWait(worker *heldMergeFoldWorker) {
	r.t.Helper()
	ctx := r.t.Context()
	issue := worker.launch.Issue
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		var waiting bool
		if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'issue_close'
			  and payload->>'claim' = $2 and last_error like '%waits for its task release%')`,
			issue, worker.launch.Claim).Scan(&waiting); err != nil {
			r.t.Fatalf("read the queued stop for %s: %v", worker.launch.Claim, err)
		}
		return waiting
	}) {
		r.t.Fatalf("the issue stop of %s did not wait for task custody to close", worker.launch.Claim)
	}
}
