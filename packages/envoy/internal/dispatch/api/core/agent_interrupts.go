package core

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type InterruptPoint struct {
	RecoveryHandle[InterruptRecovery] `dispatch:"private"`
}

// Keep stores stop on the request's key by itself, before the transaction that writes the withdrawals, so that
// a retry can write them once the session has stopped. It takes the place of the mark that BeforeOutsideWrite
// leaves, which says only that an outcome is open.
func (point InterruptPoint) Keep(ctx context.Context, s *Server, stop InterruptRecovery) error {
	args, keyed, err := point.Args(ctx, stop)
	if err != nil || !keyed {
		return err
	}
	var kept int64
	err = store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		rows, err := q.Query(ctx, requestKeyRecoveryUpdate+`(`+RecoveryPointAbsent+` or recovery ? '`+PointOutside+`')`, args...)
		if err != nil {
			return err
		}
		rows.Close()
		kept = rows.CommandTag().RowsAffected()
		return rows.Err()
	})
	if err != nil {
		return fmt.Errorf("keep the withdrawals of a stop: %w", err)
	}
	if kept == 0 {
		return ErrRequestKeyTakenOver
	}
	return nil
}
