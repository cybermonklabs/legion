package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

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

// ownerStepRunsIn is the one rule of whether the run of an owner step step names still stands,
// read in tx: issue stands unheld and that exact run is open (record.Store.RunOfNotice). An
// owner-step notice (ownerStepRuns), the boot's start that carries an owner step (the outbox's
// supervise) and the task that start holds on the architect's claim (workflowRuntime's
// stepStands) are each judged by it.
func ownerStepRunsIn(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, step record.NoticeStep) (bool, error) {
	if issue.Hold != nil {
		return false, nil
	}
	run, ran, err := records.RunOfNotice(ctx, tx, issue.Key, step)
	return err == nil && ran && run.Mark == record.RunOpen, err
}

func (r *outbox) ownerStepTold(ctx context.Context, issue string, step record.NoticeStep, told supervise.Claim, recipient string) error {
	mark, ok := ownerToldMark(told, recipient)
	if !ok {
		return nil
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		run, ok, err := r.records.RunOfNotice(ctx, tx, issue, step)
		if err != nil || !ok {
			return err
		}
		return r.records.MarkOwnerStepTold(ctx, tx, run.Ref, mark)
	}); err != nil {
		return fmt.Errorf("record whom the owner-step of %s reached: %w", issue, err)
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
