package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// TodoHeldAt is the next_at of a controller todo wake awaiting an admission pass's slot
// judgement. Like CatchUpHeldAt, it is no due moment: no clock of this daemon reaches it, so an
// outbox lane cannot publish the wake before admission judges it. The payload remains a normal
// ControllerNotice of kind TodoNotice; created_at keeps the first event's time. Admission either
// makes that row due with Store.ExpediteOutbox or consumes it with Store.DropOutboxRow, in the
// paying pass's transaction. A restart therefore needs no in-memory wake to recover.
var TodoHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// HeldTodoWake reads and locks project's held controller todo wake, or answers a zero row where
// none stands. covered says a publishable todo already waits for the project, so the held wake
// can be consumed instead of released. An ordinary event coalesces through ControllerNoticePending,
// which counts held rows too; under intake's fact lock that leaves at most one held wake per
// project. The paying pass keeps this row locked until its release or consumption commits.
//
// The scalar subquery keeps the held moment out of a custom plan's next_at value estimate.
// Otherwise statistics whose most-common values cover the table can estimate that moment at
// zero rows and favor outbox_due's timestamp-only scan over outbox_project_todo's project-keyed
// lookup. Every project's held rows share that moment, so that scan would walk other projects'
// rows.
func HeldTodoWake(ctx context.Context, tx pgx.Tx, project string) (held OutboxRow, covered bool, err error) {
	held, err = scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+`, exists (
		select 1 from outbox publishable where publishable.kind = 'controller_notice'
			and publishable.project = $1 and publishable.payload->>'kind' = 'todo'
			and publishable.next_at <> $2)
		from outbox where kind = 'controller_notice' and project = $1
			and payload->>'kind' = 'todo' and next_at = (select $2::timestamptz)
		order by id limit 1 for update`, project, TodoHeldAt), &covered)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the held todo wake of %s: %w", project, err)
	}
	return held, covered, nil
}
