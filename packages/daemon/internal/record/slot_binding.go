package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SlotBinding identifies the effective approval that keeps an issue's admission slot through
// the end of its task. Owed asks admission to account for the slot in the same transaction.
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

// LiveSlotBinding returns the binding of the issue's own tree and generation, or nil when none
// stands. A move that doesn't carry the task must not carry its slot binding.
func (issue Issue) LiveSlotBinding() *SlotBinding {
	if b := issue.SlotBinding; b != nil && b.Tree == issue.Tree && b.Generation == issue.Generation {
		return b
	}
	return nil
}

// BindSlot writes the approval's identity and whether its slot is owed together.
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

const clearSlotBindingSQL = `update issues set slot_binding_tree = null, slot_binding_generation = null,
	slot_binding_task = null, slot_binding_pr = null, slot_binding_entry = null, slot_binding_head = null,
	slot_binding_at = null, slot_binding_owed = null where `

// ClearSlotBinding ends the approval's claim to a slot without changing the slot itself. The
// issue can still stand in the same phase after a new pull request, so its already written
// past-review starts must no longer wait for a slot either. The outbox's other fences still apply.
func (s *Postgres) ClearSlotBinding(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, clearSlotBindingSQL+"key = $1 and slot_binding_tree is not null", issue)
	if err != nil {
		return fmt.Errorf("clear the admission slot binding of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	if tag.RowsAffected() != 0 {
		tag, err := tx.Exec(ctx, `update outbox set payload = payload - 'needsSlot'
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			  and payload->>'needsSlot' = 'true' and payload->>'phase' = any($2)`, issue, pastReviewSlotPhases[:])
		if err != nil {
			return fmt.Errorf("unmark the past-review starts of %s: %w", issue, err)
		}
		noteRowsWritten(ctx, tag)
	}
	return nil
}

// ClearSlotOwed keeps the approval's identity and clears the request to restore its slot.
func (s *Postgres) ClearSlotOwed(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set slot_binding_owed = false where key = $1 and slot_binding_owed`, issue)
	if err != nil {
		return fmt.Errorf("clear the owed admission slot of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// MoveSlotBinding retargets only a binding that belonged to the tree and generation carried.
func (s *Postgres) MoveSlotBinding(ctx context.Context, tx pgx.Tx, issue string, fromTree string, fromGeneration uint64, toTree string, toGeneration uint64) error {
	tag, err := tx.Exec(ctx, `update issues set slot_binding_tree = $4, slot_binding_generation = $5
		where key = $1 and slot_binding_tree = $2 and slot_binding_generation = $3`, issue, fromTree, fromGeneration, toTree, toGeneration)
	if err != nil {
		return fmt.Errorf("carry the admission slot binding of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
