package record

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// QueueTaskFinished keeps the notice with the task's end if their transaction commits.
func (s *Postgres) QueueTaskFinished(ctx context.Context, tx pgx.Tx, task TaskID, ended, reason string) error {
	row, err := NewOutboxRow(task.issue, Notice{
		Kind: TaskFinishedNotice, Role: claim.RoleArchitect, Reason: reason,
		TaskFinished: &NoticeTaskFinished{Task: task.id, Generation: task.generation, Ended: ended},
	}, time.Time{})
	if err != nil {
		return err
	}
	return s.Enqueue(ctx, tx, row)
}
