package sessionlog

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// OpenTicket is one launch right of an incarnation that the log does not yet hold as closed:
// reserved and not taken, or consumed and owing a handoff or an abort.
type OpenTicket struct {
	AttemptID  uuid.UUID
	LauncherID uuid.UUID
	LaunchKind string
	// CallID is the call a call-kind right was taken for, and empty for any other kind.
	CallID     string
	Generation int64
	State      string
	Outside    bool
}

// OpenLaunchTickets lists the rights of one incarnation in a session that are not closed, in the
// order they were reserved. Any one of them keeps the incarnation's evidence owed, so an executor
// reads this to say whether it still owes, and to find the rights it must close on an earlier
// incarnation's behalf.
func (l *PG) OpenLaunchTickets(ctx context.Context, sid uuid.UUID, executorID string, incarnation uuid.UUID) ([]OpenTicket, error) {
	var open []OpenTicket
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		open = nil
		rows, err := tx.Query(ctx, pg.Read(`select attempt_id, launcher_id, launch_kind, coalesce(call_id, ''),
				generation, state, outside
			from public.launch_tickets
			where session_id = $1 and executor_id = $2 and incarnation = $3 and state <> 'closed'
			order by seq`, sid, executorID, incarnation))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t OpenTicket
			if err := rows.Scan(&t.AttemptID, &t.LauncherID, &t.LaunchKind, &t.CallID,
				&t.Generation, &t.State, &t.Outside); err != nil {
				return err
			}
			open = append(open, t)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: read the open launch rights of %s/%s in %s: %w", executorID, incarnation, sid, err)
	}
	return open, nil
}
