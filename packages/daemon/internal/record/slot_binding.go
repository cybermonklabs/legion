package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SlotBinding identifies the effective review approval of an issue's task: its tree, generation,
// task, pull request, review entry, approved head and time. It decides no slot: a run past its
// review keeps its row by its phase (MainRule), and takes it back by its permit (Continues). The
// engine still writes it at the approval and ends it with the task, because a rollback to the
// release before this one reads it as its slot rule past the review.
type SlotBinding struct {
	Tree        string
	Generation  uint64
	Task        string
	PullRequest int
	ReviewEntry int64
	Head        string
	ApprovedAt  time.Time
}

// LiveSlotBinding returns the binding of the issue's own tree and generation, or nil when none
// stands. A move that doesn't carry the task must not carry its binding.
func (issue Issue) LiveSlotBinding() *SlotBinding {
	if b := issue.SlotBinding; b != nil && b.Tree == issue.Tree && b.Generation == issue.Generation {
		return b
	}
	return nil
}

// BindSlot writes the approval's identity. It writes no request to restore a slot
// (slot_binding_owed false): this release restores no slot from a binding, and a rollback to the
// release before finds the run holding the row its phase kept.
func (s *Postgres) BindSlot(ctx context.Context, tx pgx.Tx, issue string, b SlotBinding) error {
	tag, err := tx.Exec(ctx, `update issues set slot_binding_tree = $2, slot_binding_generation = $3,
		slot_binding_task = $4, slot_binding_pr = $5, slot_binding_entry = $6, slot_binding_head = $7,
		slot_binding_at = $8, slot_binding_owed = false where key = $1`,
		issue, b.Tree, b.Generation, b.Task, b.PullRequest, b.ReviewEntry, b.Head, b.ApprovedAt)
	if err != nil {
		return fmt.Errorf("bind the admission slot of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	noteIssueRecordRows(ctx, tag, issue)
	return nil
}

// ClearSlotBinding ends the approval's record without changing the slot or any queued start:
// whether a start waits for a slot is its phase's (SlotRule.KeepsSlotAt), not the binding's.
func (s *Postgres) ClearSlotBinding(ctx context.Context, tx pgx.Tx, issue string) error {
	return s.clearSlotBindings(ctx, tx, clearedIssue, issue)
}

// clearSlotBindings ends the bindings selected by key or tree.
func (s *Postgres) clearSlotBindings(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string) error {
	rows, err := tx.Query(ctx, `update issues set slot_binding_tree = null, slot_binding_generation = null,
		slot_binding_task = null, slot_binding_pr = null, slot_binding_entry = null, slot_binding_head = null,
		slot_binding_at = null, slot_binding_owed = null
		where `+string(by)+` = $1 and slot_binding_tree is not null returning key`, key)
	if err != nil {
		return fmt.Errorf("clear admission slot bindings for %s: %w", key, err)
	}
	cleared, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("clear admission slot bindings for %s: %w", key, err)
	}
	if len(cleared) > 0 {
		noteRecordWrite(ctx)
		noteIssueRecords(ctx, cleared...)
	}
	return nil
}
