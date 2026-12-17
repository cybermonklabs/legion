package daemon

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The review list's dismissal of the approving review (11) sets the approval to no on its one
// record, the reviewer's phases row, and moves no work back: past the review the task stays in
// accepting (spec v129 R13: a dismissal changes no work). A dismissal of another review (9) leaves
// the approval yes.
func TestAListedDismissalEndsOnlyItsRecordedApproval(t *testing.T) {
	t.Parallel()
	for _, id := range []int64{11, 9} {
		t.Run(fmt.Sprintf("dismissed-review-%d", id), func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, captureHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			var dismissed atomic.Bool
			var reads atomic.Int64
			github := reviewsStandIn(t, func() string {
				if dismissed.Load() {
					return "[" + legionReview(id, "DISMISSED", captureHead, "2026-10-08T22:15:40Z", captureHead) + "]"
				}
				return "[" + legionReview(11, "APPROVED", captureHead, "2026-10-08T22:15:40Z", captureHead) + "]"
			}, &reads)
			w := reviewReadRuntime(pool, github.URL)
			readCapture(t, w)
			if got, _ := capturePhase(t, pool); got != phase.Accepting {
				t.Fatalf("approval read left the issue in %s, want accepting", got)
			}
			dismissed.Store(true)
			readCapture(t, w)
			want := "dismissed"
			if id != 11 {
				want = "approved"
			}
			decision := rolePhaseRow(t, pool, "CAPTURE-1", claim.RoleReviewer).Decision
			if decision == nil || decision.State != want || decision.Head != captureHead {
				t.Fatalf("after listing dismissal %d the approval = %+v, want review 11 of H %s %s", id, decision, captureHead, want)
			}
			if got, _ := capturePhase(t, pool); got != phase.Accepting {
				t.Fatalf("after listing dismissal %d the issue is %s, want accepting: a dismissal moves no work", id, got)
			}
		})
	}
}
