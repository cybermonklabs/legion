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
)

// noReaderNoticeEnded records the receipt or issue fallback for the specified recipient. A copy
// queued before the cutover still names the observation under the original row ID.
func (r *outbox) noReaderNoticeEnded(ctx context.Context, row record.OutboxRow, n record.Notice, recipient store.NoReaderRecipient, outcome string) error {
	if n.Kind != record.WorkspaceNoReaderNotice {
		return nil
	}
	observed := cmp.Or(n.ResendOf, row.ID)
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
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

// noticePublished records where Envoy stored the notice, without claiming that the session took it.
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

// A newer ready or generation supersedes a catch-up only for its own architect.
func catchUpSuperseded(catchUp record.CatchUp, held supervise.Claim, issue *record.Issue) bool {
	return supervise.SaidReady(held.State) && held.Generation > catchUp.Launch || issue != nil && issue.Generation > catchUp.Generation
}
