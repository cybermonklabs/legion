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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// noReaderNoticeEnded writes how the notice row row of a pod no path can read ended for recipient,
// on the store's record of that read (store.EndNoReaderNoticeTx): outcome is store.NoReaderDelivered
// where a session of recipient took it, at this run's moment, or the reason it reached no session
// of recipient. The architect's delivery is noReaderNoticeDelivered's. A notice of any other kind
// writes nothing. The record names the row the store queued with it, so a copy an earlier release's
// re-hold queued (record.Notice.ResendOf) writes the record of the row it copies. The outbox
// deletes a row it finishes, so this record is the one word of how the notice ended that stays; a
// write that fails fails the run, and the row runs again.
func (r *outbox) noReaderNoticeEnded(ctx context.Context, row record.OutboxRow, notice record.Notice, recipient store.NoReaderRecipient, outcome string) error {
	observed, ok := noReaderNoticeRow(row.ID, notice)
	if !ok {
		return nil
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.noReaderRecordEndedTx(ctx, tx, row.Issue, observed, recipient, outcome)
	}); err != nil {
		return fmt.Errorf("record how the %s's notice row %d of %s's pod that no path can read ended: %w", recipient, observed, row.Issue, err)
	}
	return nil
}

// noReaderNoticeRow selects the record's original outbox row for a notice of a pod no path can
// read, and returns false for any other notice kind. A copy an earlier release's re-hold queued
// names its original in ResendOf.
func noReaderNoticeRow(row int64, notice record.Notice) (int64, bool) {
	if notice.Kind != record.WorkspaceNoReaderNotice {
		return 0, false
	}
	return cmp.Or(notice.ResendOf, row), true
}

// noReaderNoticeDelivered writes that a session of its architect took the publish of row, the
// notice of a pod no path can read, under the lifecycle serializer the store's record takes. It is
// written when the notice core ends the notice as reached, by Envoy's receipt that the session took
// it: a publish Envoy only stored or kept is no delivery yet. A notice of any other kind writes
// nothing.
func (r *outbox) noReaderNoticeDelivered(ctx context.Context, row record.OutboxRow, notice record.Notice) error {
	observed, ok := noReaderNoticeRow(row.ID, notice)
	if !ok {
		return nil
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.Serialize(ctx, tx); err != nil {
			return err
		}
		return r.noReaderRecordEndedTx(ctx, tx, row.Issue, observed, store.NoReaderArchitect, store.NoReaderDelivered)
	}); err != nil {
		return fmt.Errorf("record the delivery of the architect's notice row %d of %s's pod that no path can read: %w", observed, row.Issue, err)
	}
	return nil
}

// noReaderRecordEndedTx writes outcome for recipient on the record of observed. The store takes
// the lifecycle serializer before updating the record (store.EndNoReaderNoticeTx). A delivery
// records this run's moment; an undelivered ending records none. A missing record is logged only
// once the transaction commits (noReaderUnrecorded, pg.OnCommit).
func (r *outbox) noReaderRecordEndedTx(ctx context.Context, tx pgx.Tx, issue string, observed int64, recipient store.NoReaderRecipient, outcome string) error {
	recorded, err := store.EndNoReaderNoticeTx(ctx, tx, recipient, observed, outcome, r.now().UTC())
	if err != nil {
		return err
	}
	if !recorded {
		pg.OnCommit(ctx, func() {
			r.noReaderUnrecorded(issue, observed, recipient, outcome)
		})
	}
	return nil
}

// noReaderUnrecorded is the line of a write of how issue's notice row observed of a pod no path can
// read ended for recipient, as outcome, that found no record naming the row: the way back's delete
// of the records leaves none (store.EndNoReaderNoticeTx).
func (r *outbox) noReaderUnrecorded(issue string, observed int64, recipient store.NoReaderRecipient, outcome string) {
	r.log.Warn("outbox notice of a pod that no path can read names no record of that read", "row", observed, "issue", issue,
		"recipient", recipient, "outcome", outcome)
}

// noticePublished is the one line a notice a session took, or Envoy kept, writes: its kind, its
// issue, its row and the architect claim it went to, for a catch-up the generation it states, the
// launch it was written for and how many issues it lists, and for a close-wait notice the phase and
// the status of its issue the delivery read and the moment of that read (read). It is how the
// daemon's log shows which architect each notice reached, a sub-architect's catch-up at its launch
// among them.
func (r *outbox) noticePublished(row record.OutboxRow, payload record.Notice, read *closeWaitRead, architect claim.Token) {
	fields := []any{"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect}
	if payload.CatchUp != nil {
		fields = append(fields, "generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch, "issues", len(payload.CatchUp.Issues))
	}
	if read != nil {
		fields = append(fields, read.fields()...)
	}
	r.log.Info("outbox notice published", fields...)
}

// catchUpSuperseded says whether a newer catch-up than catchUp exists for its architect, the
// architect of the catch-up's own issue: held, that claim as this daemon supervises it, has said it
// is ready at a later launch than the one catchUp was written for, and that launch's ready wrote
// one (workflow's claimReady), queued or delivered; or issue, the catch-up's own issue as recorded
// now, is at a later generation — a root re-admitted, or a child re-entered — whose start writes
// one, whether it finds the claim running or relaunches it. Neither holds for a catch-up that may
// be the architect's only one: a claim relaunching or not yet ready has had no later ready, and
// one its later ready will write drops the queued copy. The newer catch-up was composed from what
// nobody claimed, so the superseded one's decisions are its own to hand over rather than leave
// with its row (the outbox's notice, workflow.Engine.HandOverKept).
func catchUpSuperseded(catchUp record.CatchUp, held supervise.Claim, issue *record.Issue) bool {
	if supervise.SaidReady(held.State) && held.Generation > catchUp.Launch {
		return true
	}
	return issue != nil && issue.Generation > catchUp.Generation
}
