package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// TodoHeldAt identifies an old controller notice that waited for an admission pass rather
// than a due time. The cutover makes it due so the outbox can finish it without publishing.
var TodoHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// HeldTodoWake locks the old placeholder in this project, or returns a zero row.
// The old admission path coalesced at most one placeholder per project under the fact lock.
// covered reports whether a publishable todo already waits.
//
// Both reads go through outbox_project_todo (project, next_at, id), which holds the controller
// todo notices alone. Every project's held wakes share one next_at, and so does every held
// catch-up (CatchUpHeldAt), so a plan that started from outbox_due's next_at equality would walk
// every project's held rows. The planner chose that plan wherever its statistics said no row
// stands at TodoHeldAt, as they say when the held rows came after the last analyze. So the held
// read bounds (project, next_at) as a row, from (project, TodoHeldAt) to (project, TodoHeldAt):
// the rows of project = $1 and next_at = $2, but bounds only an index that leads with project and
// then next_at can scan by, and outbox_due cannot. Two more choices keep the read on those bounds:
// no plain project = $1 beside them, since the scan would start from it instead and walk every
// todo notice of the project; and the order by project, next_at, id, the index's own order and
// within the bounds id order, so the limit needs no sort (an order by id alone made a walk of
// outbox_pkey the cheaper plan) (TestHeldTodoWakeReadsOnlyItsProjectsHeldRows,
// TestHeldTodoWakeDoesNotStartFromTheSharedHeldMoment).
func HeldTodoWake(ctx context.Context, tx pgx.Tx, project string) (held OutboxRow, covered bool, err error) {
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
