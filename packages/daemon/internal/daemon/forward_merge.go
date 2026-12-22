package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// forwardMergeRead closes its read-only transaction before asking Dispatch. A remote failure,
// including an older Dispatch without the route, is an answer of not read and completes the row,
// but for a Carry read (the read a pass of the task waits for), which the workflow core reads only
// once Dispatch decided it (dispatch.ForwardMergeAnswer.Carries): its failure, or an answer that
// decides nothing (a response from a Dispatch built before base_merges_only, which holds no such
// field), is the row's error, retried on the outbox's backoff. Only local record/fact failures
// retry otherwise. The delivery's event identity makes applying an answer idempotent if recording
// the row's finish fails.
func (r *outbox) forwardMergeRead(ctx context.Context, row record.OutboxRow, payload record.ForwardMergeRead) error {
	var current bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := workflow.ForwardMergeReadAt(ctx, r.records, tx, row.Issue, payload)
		current = pr != nil
		return err
	}); err != nil {
		return fmt.Errorf("read the forward-merge observation of %s: %w", row.Issue, err)
	}
	if !current {
		r.log.Info("outbox forward-merge read is no longer owed; the row finishes", "row", row.ID, "issue", row.Issue,
			"pullRequest", payload.Number, "read", payload.ID, "head", payload.Head)
		return nil
	}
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
	if _, decided := answer.Carries(); payload.Carry && !decided {
		reason := answer.Reason
		if reason == "" {
			reason = "Dispatch's answer holds no base_merges_only, and its forward_merge_only is false"
		}
		return fmt.Errorf("read whether only merges of main lead from %s to %s on %s's pull request #%d: %s",
			payload.From, payload.Head, row.Issue, payload.Number, reason)
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("forward-merge-read:%s:%d", row.Issue, row.ID),
		intake.ForwardMergeComputed{Issue: row.Issue, Read: payload, Answer: answer}, r.handlers...); err != nil {
		return fmt.Errorf("apply the forward-merge read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
	}
	return nil
}
