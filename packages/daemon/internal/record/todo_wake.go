package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// TodoHeldAt identifies an old controller notice that waited for an admission pass rather
// than a due time. The cutover settles it without making it publishable.
var TodoHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// HeldTodoWake locks this project's held todo placeholder, or returns a zero row.
// The tuple bounds and ordering select outbox_project_todo (project, next_at, id).
// A next_at-only scan walks every project's rows at TodoHeldAt. A project-only
// scan walks its publishable todos too, and ordering by id can select outbox_pkey.
func HeldTodoWake(ctx context.Context, tx pgx.Tx, project string) (OutboxRow, error) {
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
