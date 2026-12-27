package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const ownerStepStaleLine = "outbox owner-step finished undelivered: its acceptance no longer runs"

func (r *outbox) ownerStepRuns(ctx context.Context, issue string, step record.NoticeStep) (bool, error) {
	var runs bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(ctx, tx, issue)
		if err != nil || stored == nil {
			return err
		}
		runs, err = ownerStepRunsIn(ctx, tx, r.records, *stored, step)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("read whether the run of %s's owner-step still runs: %w", issue, err)
	}
	return runs, nil
}

func ownerStepRunsIn(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, step record.NoticeStep) (bool, error) {
	if issue.Hold != nil {
		return false, nil
	}
	run, ran, err := records.RunOfNotice(ctx, tx, issue.Key, step)
	return err == nil && ran && run.Mark == record.RunOpen, err
}

// ownerStepTold marks whom the owner step reached. recorded is what sendPublication says of the notice's own record:
// a superseded one has logged the epochs already, so the mark that is refused with it logs nothing.
func (r *outbox) ownerStepTold(ctx context.Context, row record.OutboxRow, step record.NoticeStep, told supervise.Claim, owner claim.Token, taken notify.Published, recorded bool) error {
	mark, ok := ownerToldMark(told, taken.Holder)
	if !ok || taken.Kept {
		return nil
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		superseded, err := earlierHolder(ctx, tx, string(owner), taken)
		if err != nil {
			return err
		}
		if superseded != nil {
			if recorded {
				r.logSuperseded(ctx, row, superseded)
			}
			return nil
		}
		run, ok, err := r.records.RunOfNotice(ctx, tx, row.Issue, step)
		if err != nil || !ok {
			return err
		}
		return r.records.MarkOwnerStepTold(ctx, tx, run.Ref, mark)
	}); err != nil {
		return fmt.Errorf("record whom the owner-step of %s reached: %w", row.Issue, err)
	}
	return nil
}

var ownerStepKey = []byte(`"ownerStep":`)

func ownerStepOfRow(row record.OutboxRow) *record.NoticeStep {
	if row.Kind != record.OutboxKindNotice || !bytes.Contains(row.Payload, ownerStepKey) {
		return nil
	}
	var notice struct {
		OwnerStep *record.NoticeStep `json:"ownerStep"`
	}
	if err := json.Unmarshal(row.Payload, &notice); err != nil {
		return nil
	}
	return notice.OwnerStep
}

func (r *outbox) finishOwnerStep(ctx context.Context, tx pgx.Tx, row record.OutboxRow, step record.NoticeStep) error {
	if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
		return err
	}
	run, ok, err := r.records.RunOfNotice(ctx, tx, row.Issue, step)
	if err != nil || !ok {
		return err
	}
	return r.records.MarkOwnerStepEnded(ctx, tx, run.Ref, r.now())
}

func ownerToldMark(told supervise.Claim, recipient string) (record.OwnerTold, bool) {
	mark := record.OwnerTold{Launch: told.Generation, Session: told.Session}
	if recipient != "" && !told.HoldsSession(recipient) {
		mark = record.OwnerTold{Session: recipient}
	}
	return mark, mark != record.OwnerTold{}
}
