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
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// approvalReadTries is how many failed tries a read asked for the review app's approval
// (record.ForwardMergeRead ForApproval) makes before the outbox records the answer that decides
// nothing: that answer ends the round's wait, and the owner is told the round is stuck. An
// attestation's read keeps trying.
const approvalReadTries = 6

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
	if _, decided := answer.Carries(); payload.Carry && !decided && (!payload.ForApproval() || row.Attempts < approvalReadTries) {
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

func (r *outbox) baseSettlement(ctx context.Context, row record.OutboxRow) error {
	unlock := r.issueLocks.Lock(row.Issue)
	defer unlock()
	return store.TransactScoped(ctx, r.pool, "settle "+row.Issue+" after a base push", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.engine.SettleIssue(ctx, tx, row.Issue); err != nil {
			return err
		}
		return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
}

func (r *outbox) baseRecheck(ctx context.Context, row record.OutboxRow, work record.BaseRecheck) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		pulls, err := r.engine.DiscoverBaseRechecks(ctx, tx, work)
		if err != nil {
			return err
		}
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		if len(pulls) == 0 {
			return nil
		}
		read, err := record.NewOutboxRow(row.Issue, record.BaseMergeRead{Repo: work.Repo, Branch: work.Branch, Pulls: pulls}, r.now())
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, read)
	})
}
