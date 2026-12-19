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
// including an older Dispatch without the route, is an answer of not read and completes the row.
// With an answer that read, it also reads who wrote each commit the base lacks (readCommitAuthors,
// INFRA-3570 S3): the workflow core ends the approval at a commit of its approver, so an answer
// whose authors were not read is no read at all, and the approval stays pending. Only local
// record/fact failures retry through the ordinary outbox mechanism. The delivery's event identity
// makes applying an answer idempotent if recording the row's finish fails.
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
	var authors []string
	if answer.Read {
		var err error
		switch {
		case r.readCommitAuthors == nil:
			err = fmt.Errorf("the forward-merge read has no GitHub read of its commits")
		default:
			authors, err = r.readCommitAuthors(ctx, payload)
		}
		if err != nil {
			answer = dispatch.ForwardMergeAnswer{From: payload.From, To: payload.Head,
				Reason: storetext.FarSideError("the commits' authors were not read: " + err.Error())}
			authors = nil
		}
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("forward-merge-read:%s:%d", row.Issue, row.ID),
		intake.ForwardMergeComputed{Issue: row.Issue, Read: payload, Answer: answer, Authors: authors}, r.handlers...); err != nil {
		return fmt.Errorf("apply the forward-merge read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
	}
	return nil
}
