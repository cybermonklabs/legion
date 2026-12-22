package record

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
// project. A raise is held where the carrier holds it due at TodoHeldAt, and publishable where it
// holds it due at any other moment, so the book names both (raises.HeldWhere, a raise this
// transaction wrote among them), and the statement reads and locks only the oldest held raise
// whose identity still stands, and asks only whether one of the publishable ones still stands: the
// paying pass keeps that one raise locked until its release or consumption commits, as it kept the
// one held row, and reads no other todo raise of the project.
func HeldTodoWake(ctx context.Context, tx pgx.Tx, project string) (held OutboxRow, covered bool, err error) {
	todos := raises.HeldWhere(tx, func(e raises.Entry) bool {
		owner, _, _ := strings.Cut(e.Issue, "-")
		return e.Kind == string(OutboxKindControllerNotice) && e.SubKind == string(TodoNotice) && owner == project
	})
	entries := make(map[int64]raises.Entry, len(todos))
	var heldIDs, publishable []int64
	for _, e := range todos {
		if e.NextAt.Equal(TodoHeldAt) {
			heldIDs = append(heldIDs, e.ID)
			entries[e.ID] = e
		} else {
			publishable = append(publishable, e.ID)
		}
	}
	if len(heldIDs) == 0 {
		return OutboxRow{}, false, nil
	}
	err = tx.QueryRow(ctx, `select id, kind, issue, created_at,
			exists (select 1 from message_raises publishable where publishable.id = any($2))
		from message_raises where id = any($1) order by id limit 1 for update`, heldIDs, publishable).
		Scan(&held.ID, &held.Kind, &held.Issue, &held.CreatedAt, &covered)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the held todo wake of %s: %w", project, err)
	}
	entry := entries[held.ID]
	held.Payload, held.NextAt, held.Attempts, held.LastError = entry.Payload, entry.NextAt, entry.Attempts, entry.LastError
	return held, covered, nil
}
