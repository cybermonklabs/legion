package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var TodoHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

func HeldTodoWake(ctx context.Context, tx pgx.Tx, project string) (OutboxRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return OutboxRow{}, err
	}
	held, err := scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+`
		from outbox where kind = 'controller_notice' and payload->>'kind' = 'todo'
			and (project, next_at) >= ($1, $2) and (project, next_at) <= ($1, $2)
		order by project, next_at, id limit 1 for update`, project, TodoHeldAt))
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, nil
	}
	if err != nil {
		return OutboxRow{}, fmt.Errorf("read the held todo wake of %s: %w", project, err)
	}
	return held, nil
}
