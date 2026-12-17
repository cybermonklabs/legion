package daemon

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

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
			var pr *record.PullRequest
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				pr, err = w.records.PullRequestByNumber(ctx, tx, "acme/widgets", 86)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			want, at := "dismissed", phase.Reviewing
			if id != 11 {
				want, at = "approved", phase.Accepting
			}
			var decision *record.ReviewDecision
			if pr != nil {
				decision = pr.ReviewDecision
			}
			if decision == nil || decision.State != want || decision.Head != captureHead {
				t.Fatalf("after listing dismissal %d the approval = %+v, want review 11 of H %s %s", id, decision, captureHead, want)
			}
			if got, _ := capturePhase(t, pool); got != at {
				t.Fatalf("after listing dismissal %d the issue is %s, want %s", id, got, at)
			}
		})
	}
}
