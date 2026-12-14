package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// BacklogStatus is the Dispatch status that pauses an issue (R36): an issue in the workflow moved
// to it keeps its generation, plan, tasks, steps and claims, its work is saved to origin, and a
// todo brings it back at the same place once admission gives it a slot.
const BacklogStatus = "backlog"

// BacklogPause is an issue's pause by a move to backlog (Issue.Backlog). At is the move. SavedAt
// is when every working copy's unsaved work was on origin, its claims were stopped and its pod
// released; nil while the save has still to succeed, during which the issue keeps its slot
// (SlotRule.KeepsSlot). SaveFailure is why the last save failed, "" before any failed and once
// one succeeded.
type BacklogPause struct {
	At          time.Time
	SavedAt     *time.Time
	SaveFailure string
}

// SavingForBacklog is whether a move to backlog paused issue and its save has still to succeed.
func (i Issue) SavingForBacklog() bool {
	return i.Backlog != nil && i.Backlog.SavedAt == nil
}

// StoppedForBacklog is whether a move to backlog paused issue and its save succeeded: its agents
// stand stopped with their sessions kept until admission brings it back.
func (i Issue) StoppedForBacklog() bool {
	return i.Backlog != nil && i.Backlog.SavedAt != nil
}

// ReturnsFromBacklog is whether a todo brought a saved pause back into the workflow: the issue
// waits in the line for a slot (Waiting, LineReturnedFromBacklog), and its promotion starts its
// claims where they stopped.
func (i Issue) ReturnsFromBacklog() bool {
	return i.StoppedForBacklog() && InWorkflow(i)
}

// backlogPauseOf is the pause the issue columns read hold.
func backlogPauseOf(at, savedAt *time.Time, failure string) *BacklogPause {
	if at == nil {
		return nil
	}
	pause := &BacklogPause{At: at.UTC(), SaveFailure: failure}
	if savedAt != nil {
		utc := savedAt.UTC()
		pause.SavedAt = &utc
	}
	return pause
}

func (s *Postgres) PauseForBacklog(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_paused_at = $2, backlog_saved_at = null, backlog_save_failure = ''
		where key = $1`, issue, at.UTC())
	if err != nil {
		return fmt.Errorf("pause %s for backlog: %w", issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("pause %s for backlog: issue not found", issue)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) BacklogSaved(ctx context.Context, tx pgx.Tx, issue string, generation uint64, pushed bool, at time.Time) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_saved_at = $2, backlog_save_failure = '',
			saved_work_generation = case when $3 then $4 else saved_work_generation end
		where key = $1 and backlog_paused_at is not null`, issue, at.UTC(), pushed, int64(generation))
	if err != nil {
		return fmt.Errorf("record the backlog save of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) BacklogSaveFailed(ctx context.Context, tx pgx.Tx, issue, failure string) (bool, error) {
	var before string
	err := tx.QueryRow(ctx, `select backlog_save_failure from issues
		where key = $1 and backlog_paused_at is not null and backlog_saved_at is null for update`, issue).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("record the failed backlog save of %s: %w", issue, err)
	}
	tag, err := tx.Exec(ctx, `update issues set backlog_save_failure = $2 where key = $1`, issue, failure)
	if err != nil {
		return false, fmt.Errorf("record the failed backlog save of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return before == "", nil
}

func (s *Postgres) EndBacklogPause(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_paused_at = null, backlog_saved_at = null, backlog_save_failure = ''
		where key = $1 and backlog_paused_at is not null`, issue)
	if err != nil {
		return fmt.Errorf("end the backlog pause of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
