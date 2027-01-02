package core

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type OutageEndWrite struct {
	Project  string                         `json:"-" dispatch:"private"`
	Input    LegionOutageInput              `json:"-" dispatch:"private"`
	Recovery RecoveryHandle[OutageRecovery] `json:"-" dispatch:"private"`
	answer   OutageRecovery
}

func (o *OutageEndWrite) Prepare(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	current, ended, found, err := ReadOutageItem(ctx, tx, o.Project, o.Input.Item)
	if err != nil {
		return false, err
	}
	if !found || current != issue {
		return false, fmt.Errorf("outage item %s/%d has no matching issue: %w", o.Project, o.Input.Item, pgx.ErrNoRows)
	}
	seen, err := ReadOutageEffect(ctx, tx, o.Project, o.Input)
	if err != nil {
		return false, err
	}
	disposition := OutageApplied
	if ended {
		disposition = OutageOnlyRecorded
	}
	if seen {
		disposition = OutageAlreadyRecorded
	}
	o.answer = OutageRecovery{Answer: LegionOutageRecord{Project: o.Project, Item: o.Input.Item, Issue: issue, Ended: true}, Disposition: disposition}
	if !seen {
		return false, nil
	}
	return true, o.Recovery.Bind(ctx, tx, o.answer)
}

func (o *OutageEndWrite) Queue(ctx context.Context, b *store.WriteBatch, changedIssue bool) error {
	if changedIssue {
		o.answer.Disposition = OutageApplied
	}
	b.Queue("end outage item", `update core_outage_items set ended = true, closed_at = coalesce(closed_at, now()) where project = $1 and item = $2`, o.Project, o.Input.Item)
	QueueOutageEffect(b, o.Project, o.Input)
	return o.Recovery.Queue(ctx, b, o.answer)
}

func (o *OutageEndWrite) Answer() OutageRecovery { return o.answer }
