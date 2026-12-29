package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
)

var TodoHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

func HeldTodoWake(ctx context.Context, tx pgx.Tx, project string) (held OutboxRow, covered bool, err error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return OutboxRow{}, false, err
	}
	held, err = scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+`, exists (
		select 1 from outbox publishable where publishable.kind = 'controller_notice'
			and publishable.project = $1 and publishable.payload->>'kind' = 'todo'
			and publishable.next_at <> $2)
		from outbox where kind = 'controller_notice' and payload->>'kind' = 'todo'
			and (project, next_at) >= ($1, $2) and (project, next_at) <= ($1, $2)
		order by project, next_at, id limit 1 for update`, project, TodoHeldAt), &covered)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the held todo wake of %s: %w", project, err)
	}
	return held, covered, nil
}
