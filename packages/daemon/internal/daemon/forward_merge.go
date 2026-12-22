package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// forwardMergeRead asks Dispatch for a forward-merge read its validator found still owed
// (validateForwardMergeRead, whose read-only transaction has closed before Dispatch is asked). A
// remote failure, including an older Dispatch without the route, is an answer of not read and
// completes the row. Only local record/fact failures retry through the ordinary outbox mechanism.
// The delivery's event identity makes applying an answer idempotent if recording the row's finish
// fails.
func (r *outbox) forwardMergeRead(ctx context.Context, row record.OutboxRow, payload record.ForwardMergeRead, _ struct{}) error {
	answer := dispatch.ForwardMergeAnswer{From: payload.From, To: payload.Head}
	switch {
	case payload.From == "":
		answer.Reason = "the current reviewer row holds no authoritative approved head"
	case payload.BaseBranch == "":
		answer.Reason = "the pull request holds no base branch"
	case r.dispatch == nil:
		answer.Reason = "the forward-merge read has no Dispatch client"
	default:
		got, err := r.dispatch.ForwardMerges(ctx, payload.Repo, payload.BaseBranch, payload.From, payload.Head)
		if err != nil {
			answer.Reason = storetext.FarSideError(err.Error())
		} else {
			answer = got
		}
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("forward-merge-read:%s:%d", row.Issue, row.ID),
		intake.ForwardMergeComputed{Issue: row.Issue, Read: payload, Answer: answer}, r.handlers...); err != nil {
		return fmt.Errorf("apply the forward-merge read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
	}
	return nil
}
