package daemon

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

func (r *outbox) noticeCarrierFailed(ctx context.Context, row record.OutboxRow, id string, carrier notice.Carrier, cause error) (noticeRun, error) {
	var run noticeRun
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = lockNoticeRun(ctx, tx, r.dispatchProject)
		if err != nil {
			return err
		}
		at := core.Time(r.now().UnixMilli())
		result := notice.CarrierStep(r.noticeLimits(), run.State, notice.CarrierFailedEvent(id, carrier, at))
		if contributed := result.Outage; contributed.Carrier != "" {
			origin, _ := outboxRowOfNotice(contributed.ID)
			if err := r.carryNoticeOutage(ctx, tx, row.Issue, origin, contributed.Carrier, storetext.FarSideError(cause.Error()), true); err != nil {
				return err
			}
		}
		recordNoticeTransition(&run, result, "")
		return r.saveNoticeRun(ctx, tx, &run, slices.Clone(result.Effects))
	})
	return run, err
}

func (r *outbox) noticeCarrierDone(ctx context.Context, row record.OutboxRow, f notice.Effect, carrier notice.Carrier) (noticeRun, error) {
	return r.settleOwedWith(ctx, f.ID, f, nil, noticeProgress{}, func(ctx context.Context, tx pgx.Tx) error {
		if carrier == notice.IssueCarrier {
			pg.OnCommit(ctx, func() {
				r.log.Info("outbox notice written on its issue: its recipient cannot take it, and no agent carries it", "row", row.ID, "issue", row.Issue)
			})
		}
		return r.carryNoticeOutage(ctx, tx, row.Issue, row.ID, carrier, "", false)
	})
}

func (r *outbox) carryNoticeOutage(ctx context.Context, tx pgx.Tx, issue string, origin int64, carrier notice.Carrier, reason string, failed bool) error {
	return corerun.CarryNoticeOutage(ctx, tx, r.dispatchProject, issue, origin, string(carrier), reason, failed,
		func(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
			row, err := record.NewOutboxRow(issue, payload, r.now().UTC())
			if err != nil {
				return err
			}
			return r.records.Enqueue(ctx, tx, row)
		})
}
