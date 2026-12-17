package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// BacklogStatus is the Dispatch status that pauses an issue (R36): an issue in the workflow moved
// to it keeps its generation, plan, tasks, steps and claims, its agents' sessions end with their
// sessions kept, and a todo brings it back at the same place once admission gives it a slot.
const BacklogStatus = "backlog"

// BacklogPause is an issue's pause by a move to backlog (Issue.Backlog). At is the move. The move
// is a person saying stop now: every running turn of the issue is cut off, its sessions end and its
// slot comes back at once. Nothing is saved; every turn's end pushes, so what a cut turn had not
// pushed is the most a pause loses.
type BacklogPause struct {
	At time.Time
}

// StoppedForBacklog is whether a move to backlog paused issue: its agents' sessions are ended, or
// being ended, with their sessions kept, until admission brings it back.
func (i Issue) StoppedForBacklog() bool {
	return i.Backlog != nil
}

// ReturnsFromBacklog is whether a todo brought a pause back into the workflow: the issue stands in
// the line (Waiting, LineReturnedFromBacklog), and its promotion starts its claims where they
// stopped, on the slot admission gives it.
func (i Issue) ReturnsFromBacklog() bool {
	return i.StoppedForBacklog() && InWorkflow(i)
}

func backlogPauseOf(at *time.Time) *BacklogPause {
	if at == nil {
		return nil
	}
	return &BacklogPause{At: at.UTC()}
}

func (s *Postgres) PauseForBacklog(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_paused_at = $2 where key = $1`, issue, at.UTC())
	if err != nil {
		return fmt.Errorf("pause %s for backlog: %w", issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("pause %s for backlog: issue not found", issue)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) EndBacklogPause(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set backlog_paused_at = null where key = $1 and backlog_paused_at is not null`, issue)
	if err != nil {
		return fmt.Errorf("end the backlog pause of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
