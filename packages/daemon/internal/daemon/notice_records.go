package daemon

import (
	"cmp"
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (r *outbox) noReaderNoticeEnded(ctx context.Context, row record.OutboxRow, n record.Notice, recipient store.NoReaderRecipient, outcome string) error {
	if n.Kind != record.WorkspaceNoReaderNotice {
		return nil
	}
	observed := cmp.Or(n.ResendOf, row.ID)
	if err := store.TransactScoped(ctx, r.pool, "end a no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		found, err := store.EndNoReaderNoticeTx(ctx, tx, recipient, observed, outcome, r.now().UTC())
		if err == nil && !found {
			pg.OnCommit(ctx, func() {
				r.log.Warn("outbox notice of a pod that no path can read names no record of that read", "row", observed,
					"issue", row.Issue, "recipient", recipient, "outcome", outcome)
			})
		}
		return err
	}); err != nil {
		return fmt.Errorf("record the %s notice %d of the unreadable pod of %s: %w", recipient, observed, row.Issue, err)
	}
	return nil
}

func (r *outbox) noticePublished(row record.OutboxRow, n record.Notice, read *closeWaitRead, architect claim.Token) {
	fields := []any{"row", row.ID, "kind", n.Kind, "issue", row.Issue, "architect", architect}
	if n.CatchUp != nil {
		fields = append(fields, "generation", n.CatchUp.Generation, "launch", n.CatchUp.Launch, "issues", len(n.CatchUp.Issues))
	}
	if read != nil {
		fields = append(fields, read.fields()...)
	}
	r.log.Info("outbox notice published", fields...)
}

func catchUpSuperseded(catchUp record.CatchUp, held supervise.Claim, issue *record.Issue) bool {
	return supervise.SaidReady(held.State) && held.Generation > catchUp.Launch || issue != nil && issue.Generation > catchUp.Generation
}
