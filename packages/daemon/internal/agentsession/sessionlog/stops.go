package sessionlog

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// ExecutorStop is a pending stop for a call whose terminal result is already in the log.
// Epoch fences the stop, but does not identify the obligation; Session and Call do.
type ExecutorStop struct {
	Session   uuid.UUID
	Call      string
	Epoch     int64
	Namespace bool
}

// ExecutorStops lists pending stops for the executor's live registration. An old or absent
// registration sees no stops. The session need not have a live driver.
func (l *PG) ExecutorStops(ctx context.Context, id string, incarnation uuid.UUID) ([]ExecutorStop, error) {
	var stops []ExecutorStop
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		stops = stops[:0]
		rows, err := tx.Query(ctx, pg.Read(`select stop.session_id, stop.call_id, greatest(stop.epoch, s.lease_epoch),
			coalesce((select started.body ->> 'namespace' = 'true' from events started
				where started.session_id = stop.session_id and started.call_id = stop.call_id
				and started.kind = 'tool_started' limit 1), false)
			from executor_stops stop
			join executors e on e.id = stop.executor_id
			join sessions s on s.id = stop.session_id
			where e.id = $1 and e.incarnation = $2 and e.expires_at > clock_timestamp()
			order by stop.session_id, stop.call_id`, id, incarnation))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var stop ExecutorStop
			if err := rows.Scan(&stop.Session, &stop.Call, &stop.Epoch, &stop.Namespace); err != nil {
				return err
			}
			stops = append(stops, stop)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: read stops for executor %s: %w", id, err)
	}
	return stops, nil
}

// FinishExecutorStop acknowledges a completed stop without changing the call's result.
// An acknowledgement from the current registration may be repeated; stale registrations fail.
func (l *PG) FinishExecutorStop(ctx context.Context, reporter ExecutorCredential, stop ExecutorStop) error {
	if reporter.ExecutorID == "" || reporter.Incarnation == uuid.Nil || reporter.Token == "" {
		return ErrFenced
	}
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := redactBearerErrors(ctx, tx); err != nil {
			return err
		}
		var current bool
		if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_finish_executor_stop_v2($1, $2, $3, $4, $5)`,
			reporter.ExecutorID, reporter.Incarnation, bearerParameter{token: reporter.Token}, stop.Session, stop.Call)).Scan(&current); err != nil {
			return err
		}
		if !current {
			return ErrFenced
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sessionlog: finish stop for executor %s, session %s call %s: %w", reporter.ExecutorID, stop.Session, stop.Call, err)
	}
	return nil
}
