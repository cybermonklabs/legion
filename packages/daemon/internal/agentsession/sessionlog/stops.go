package sessionlog

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
)

// ExecutorStop is a pending stop for a call whose terminal result is already in the log.
// Epoch fences the stop, but does not identify the obligation; Session and Call do.
type ExecutorStop struct {
	Session uuid.UUID
	Call    string
	Epoch   int64
}

// ExecutorStops lists pending stops for the executor's live registration. An old or absent
// registration sees no stops. The session need not have a live driver.
func (l *PG) ExecutorStops(ctx context.Context, id string, incarnation uuid.UUID) ([]ExecutorStop, error) {
	var stops []ExecutorStop
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		stops = stops[:0]
		rows, err := tx.Query(ctx, pg.Read(`select stop.session_id, stop.call_id, greatest(stop.epoch, s.lease_epoch)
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
			if err := rows.Scan(&stop.Session, &stop.Call, &stop.Epoch); err != nil {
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
func (l *PG) FinishExecutorStop(ctx context.Context, id string, incarnation uuid.UUID, stop ExecutorStop) error {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var current bool
		if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_finish_executor_stop($1, $2, $3, $4)`,
			id, incarnation, stop.Session, stop.Call)).Scan(&current); err != nil {
			return err
		}
		if !current {
			return ErrNoExecutor
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sessionlog: finish stop for executor %s, session %s call %s: %w", id, stop.Session, stop.Call, err)
	}
	return nil
}
