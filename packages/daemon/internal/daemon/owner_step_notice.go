package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const ownerStepStaleLine = "outbox owner-step finished undelivered: its acceptance no longer runs"

func (r *outbox) ownerStepRuns(ctx context.Context, issue string, step record.NoticeStep) (bool, error) {
	var runs bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(ctx, tx, issue)
		if err != nil || stored == nil || stored.Hold != nil {
			return err
		}
		run, ran, err := r.records.RunOfNotice(ctx, tx, issue, step)
		runs = err == nil && ran && run.Mark == record.RunOpen
		return err
	})
	if err != nil {
		return false, fmt.Errorf("read whether the run of %s's owner-step still runs: %w", issue, err)
	}
	return runs, nil
}

func (r *outbox) ownerStepTold(ctx context.Context, issue string, step record.NoticeStep, session string) error {
	if session == "" {
		return nil
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		run, ok, err := r.records.RunOfNotice(ctx, tx, issue, step)
		if err != nil || !ok {
			return err
		}
		return r.records.MarkOwnerStepTold(ctx, tx, run.Ref, record.OwnerTold{Session: session})
	}); err != nil {
		return fmt.Errorf("record whom the owner-step of %s reached: %w", issue, err)
	}
	return nil
}

func (r *outbox) keepOwnerStepFallback(ctx context.Context, issue string, step record.NoticeStep) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, ok, err := r.records.RunOfNotice(ctx, tx, issue, step)
		if err != nil || !ok {
			return err
		}
		_, err = r.records.MarkProcessed(ctx, tx, record.OwnerStepFallbackSource, run.Ref.OwnerStepFallbackID())
		return err
	})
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
