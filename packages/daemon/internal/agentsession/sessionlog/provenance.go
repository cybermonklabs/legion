package sessionlog

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// ToolCallStart is what the log holds of one call's start in a session: the session's root,
// whether a tool_started for the call committed in that session, whether that started call is still
// open, whether that start is under the session's live lease, and the tool the call's plan names,
// empty for a call that did not start.
type ToolCallStart struct {
	Root    uuid.UUID
	Started bool
	Open    bool
	Live    bool
	Tool    string
}

// ToolCallStart reads the start of call callID in session sid, its plan, and the session's lease,
// in one statement judged by the database's clock as the fence is. Open holds when the call started
// and the session still lists it among its open calls, which its tool_result takes it out of. Live
// holds when the start's epoch is the session's lease epoch, that lease has not run out, and the
// session is open and not set aside. A call the session holds no tool_started for answers Started
// and Open false and no tool; an unknown session answers ErrNoSession. The start and the plan are
// read through the call index.
func (l *PG) ToolCallStart(ctx context.Context, sid uuid.UUID, callID string) (ToolCallStart, error) {
	var start ToolCallStart
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select s.root_id, started.seq is not null,
				started.seq is not null and $2 = any(s.open_calls),
				coalesce(started.epoch = s.lease_epoch and s.lease_expires_at > clock_timestamp()
					and s.state = 'open' and not s.quarantined, false),
				coalesce(case when started.seq is not null then planned.body ->> 'name' end, '')
			from sessions s
			left join events started on started.session_id = s.id and started.call_id = $2
				and started.kind = 'tool_started'
			left join events planned on planned.session_id = s.id and planned.call_id = $2
				and planned.kind = 'tool_planned'
			where s.id = $1`, sid, callID)).Scan(&start.Root, &start.Started, &start.Open, &start.Live, &start.Tool)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoSession
		}
		return err
	})
	if err != nil {
		return ToolCallStart{}, fmt.Errorf("sessionlog: the start of %s call %s: %w", sid, callID, err)
	}
	return start, nil
}
