package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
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

// ClearSlotBinding ends the approval's claim to a slot without changing the slot itself. The
// issue can still stand in the same phase after a new pull request, so its already written
// past-review starts must no longer wait for a slot either. The outbox's other fences still apply.
func (s *Postgres) ClearSlotBinding(ctx context.Context, tx pgx.Tx, issue string) error {
	return s.clearSlotBindings(ctx, tx, clearedIssue, issue)
}

// clearSlotBindings ends the bindings selected by key or tree. Only issues whose binding ends
// lose the slot mark on their queued past-review starts, in the same statement. A start this build
// cannot read (outboxread.LockReadable) keeps its mark.
func (s *Postgres) clearSlotBindings(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string) error {
	locked, err := outboxread.LockReadable(ctx, tx, `issue in (select key from issues where `+string(by)+` = $1 and slot_binding_tree is not null)
		and `+phaseStartRow+` and payload->>'needsSlot' = 'true' and payload->>'phase' = any($2)`, key, pastReviewSlotPhases[:])
	if err != nil {
		return fmt.Errorf("clear admission slot bindings and unmark their starts for %s: %w", key, err)
	}
	var cleared bool
	err = tx.QueryRow(ctx, `with cleared as (
		update issues set slot_binding_tree = null, slot_binding_generation = null,
			slot_binding_task = null, slot_binding_pr = null, slot_binding_entry = null, slot_binding_head = null,
			slot_binding_at = null, slot_binding_owed = null
		where `+string(by)+` = $1 and slot_binding_tree is not null returning key
	), unmarked as (
		update outbox set payload = payload - 'needsSlot'
		where issue in (select key from cleared) and `+phaseStartRow+`
			and payload->>'needsSlot' = 'true' and payload->>'phase' = any($2) and outbox.id = any($3) and `+string(outboxReadable)+`
	)
	select exists (select 1 from cleared)`, key, pastReviewSlotPhases[:], locked.IDs).Scan(&cleared)
	if err != nil {
		return fmt.Errorf("clear admission slot bindings and unmark their starts for %s: %w", key, err)
	}
	if cleared {
		noteRecordWrite(ctx)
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
