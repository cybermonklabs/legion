package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/raises"
)

// TodoHeldAt is the moment a controller todo wake awaiting an admission pass's slot judgement is
// due at in the carrier. Like CatchUpHeldAt, it is no due moment: no clock of this daemon reaches
// it, so an outbox lane cannot publish the wake before admission judges it. The payload remains a
// normal ControllerNotice of kind TodoNotice; created_at keeps the first event's time. Admission
// either makes that raise due with Store.ExpediteOutbox or consumes it with Store.DropOutboxRow,
// in the paying pass's transaction. The hold is the carrier's, in memory: the wake names nothing
// but its kind, so a boot that finds its raise with no words in memory rebuilds it held.
var TodoHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// HeldTodoWake reads and locks project's held controller todo wake, or answers a zero row where
// none stands. covered says a publishable todo already waits for the project, so the held wake
// can be consumed instead of released. An ordinary event coalesces through ControllerNoticePending,
// which counts held raises too; under intake's fact lock that leaves at most one held wake per
// project. The paying pass keeps every todo raise of the project locked until its release or
// consumption commits. A raise is held where the carrier holds it due at TodoHeldAt, and
// publishable where it holds it due at any other moment.
func HeldTodoWake(ctx context.Context, tx pgx.Tx, project string) (held OutboxRow, covered bool, err error) {
	rows, err := tx.Query(ctx, `select id, kind, issue, created_at from message_raises
		where kind = 'controller_notice' and project = $1 and sub_kind = 'todo'
		order by id for update`, project)
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the held todo wake of %s: %w", project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var row OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.CreatedAt); err != nil {
			return OutboxRow{}, false, fmt.Errorf("read the held todo wake of %s: %w", project, err)
		}
		entry, ok := raises.Held(tx, row.ID)
		if !ok {
			continue
		}
		if !entry.NextAt.Equal(TodoHeldAt) {
			covered = true
			continue
		}
		if held.ID == 0 {
			row.Payload, row.NextAt, row.Attempts, row.LastError = entry.Payload, entry.NextAt, entry.Attempts, entry.LastError
			held = row
		}
	}
	if err := rows.Err(); err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the held todo wake of %s: %w", project, err)
	}
	return held, covered, nil
}
