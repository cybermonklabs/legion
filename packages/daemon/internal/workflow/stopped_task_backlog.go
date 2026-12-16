package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// BacklogStoppedTasks moves to backlog each issue whose tasks a release before stopped. It is a
// stub until its rules land.
func (e *Engine) BacklogStoppedTasks(ctx context.Context, tx pgx.Tx) ([]string, error) {
	return nil, nil
}
