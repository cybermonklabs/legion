package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type SlotBinding struct {
	Tree        string
	Generation  uint64
	Task        string
	PullRequest int
	ReviewEntry int64
	Head        string
	ApprovedAt  time.Time
	Owed        bool
}

func (issue Issue) LiveSlotBinding() *SlotBinding {
	if b := issue.SlotBinding; b != nil && b.Tree == issue.Tree && b.Generation == issue.Generation {
		return b
	}
	return nil
}

func (s *Postgres) BindSlot(ctx context.Context, tx pgx.Tx, issue string, b SlotBinding) error {
	tag, err := tx.Exec(ctx, `update issues set slot_binding_tree = $2, slot_binding_generation = $3,
		slot_binding_task = $4, slot_binding_pr = $5, slot_binding_entry = $6, slot_binding_head = $7,
		slot_binding_at = $8, slot_binding_owed = $9 where key = $1`,
		issue, b.Tree, b.Generation, b.Task, b.PullRequest, b.ReviewEntry, b.Head, b.ApprovedAt, b.Owed)
	if err != nil {
		return fmt.Errorf("bind the admission slot of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) ClearSlotBinding(ctx context.Context, tx pgx.Tx, issue string) error {
	return s.clearSlotBindings(ctx, tx, clearedIssue, issue)
}

// A start whose grant no record names gets the unmark as its hold end. The gauge counts from the
// latest of the start's first failure or due time, its hold end and a pause end, so the unmark is
// the earliest time its age can count from. The statement takes one clock reading and uses it both
// to decide whether the lease is still live and to stamp the release. The unmark time is the
// database's clock and the gauge reads the daemon's, so that age is off by their skew, and never
// below zero.
func (s *Postgres) clearSlotBindings(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string) error {
	var cleared bool
	err := tx.QueryRow(ctx, `with unmarked_at as (
		select clock_timestamp() as at
	), cleared as (
		update issues set slot_binding_tree = null, slot_binding_generation = null,
			slot_binding_task = null, slot_binding_pr = null, slot_binding_entry = null, slot_binding_head = null,
			slot_binding_at = null, slot_binding_owed = null
		where `+string(by)+` = $1 and slot_binding_tree is not null returning key
	), unmarked as (
		update outbox set payload = payload - 'needsSlot',
			hold_released_at = greatest(hold_released_at,
				coalesce(case when lease_until > (select at from unmarked_at) then lease_slot_admitted_at end,
					(select slots.admitted_at from slots where slots.issue = outbox.issue),
					(select at from unmarked_at))) -- the clear statement's time, so the age includes no barrier wait
		where issue in (select key from cleared) and `+phaseStartRow+`
			and payload->>'needsSlot' = 'true' and payload->>'phase' = any($2)
	)
	select exists (select 1 from cleared)`, key, pastReviewSlotPhases[:]).Scan(&cleared)
	if err != nil {
		return fmt.Errorf("clear admission slot bindings and unmark their starts for %s: %w", key, err)
	}
	if cleared {
		noteRecordWrite(ctx)
	}
	return nil
}

func (s *Postgres) ClearSlotOwed(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set slot_binding_owed = false where key = $1 and slot_binding_owed`, issue)
	if err != nil {
		return fmt.Errorf("clear the owed admission slot of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
