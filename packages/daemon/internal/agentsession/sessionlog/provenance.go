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
// whether a tool_started for the call committed in that session, and whether that start is under
// the session's live lease.
type ToolCallStart struct {
	Root    uuid.UUID
	Started bool
	Live    bool
}

// ToolCallStart reads the start of call callID in session sid, and the session's lease, in one
// statement judged by the database's clock as the fence is. Live holds when the start's epoch is
// the session's lease epoch, that lease has not run out, and the session is open and not set
// aside. A call the session holds no tool_started for answers Started false; an unknown session
// answers ErrNoSession. The start is read through the call index.
func (l *PG) ToolCallStart(ctx context.Context, sid uuid.UUID, callID string) (ToolCallStart, error) {
	var start ToolCallStart
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select s.root_id, started.seq is not null,
				coalesce(started.epoch = s.lease_epoch and s.lease_expires_at > clock_timestamp()
					and s.state = 'open' and not s.quarantined, false)
			from sessions s
			left join events started on started.session_id = s.id and started.call_id = $2
				and started.kind = 'tool_started'
			where s.id = $1`, sid, callID)).Scan(&start.Root, &start.Started, &start.Live)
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
