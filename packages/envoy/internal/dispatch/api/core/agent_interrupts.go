package core

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InterruptRecovery is a stop that its session answered: what it withdrew, and whose press it was.
type InterruptRecovery struct {
	Actor     model.Actor `json:"actor"`
	SessionID string      `json:"session_id"`
	TurnID    string      `json:"turn_id"`
	Withdrawn []string    `json:"withdrawn"`
	PressedAt time.Time   `json:"pressed_at"`
}

type InterruptPoint struct {
	RecoveryHandle[InterruptRecovery] `dispatch:"private"`
}

// Keep stores stop on the request's key by itself, before the transaction that writes the withdrawals, so that
// a retry can write them once the session has stopped. It takes the place of the mark that BeforeOutsideWrite
// leaves, which says only that an outcome is open.
func (point InterruptPoint) Keep(ctx context.Context, s *Server, stop InterruptRecovery) error {
	args, keyed, err := point.args(ctx, stop)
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

// Drop takes the stop from the request's key in tx, whose commit stores a refusal there: each repeat then gets that refusal.
func (point InterruptPoint) Drop(ctx context.Context, tx pgx.Tx) error {
	args, keyed, err := point.args(ctx, InterruptRecovery{})
	if err != nil || !keyed {
		return err
	}
	args[3] = nil
	if err := store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, requestKeyRecoveryUpdate+`not recovery ? '`+PointOutside+`'`, args...)
		return err
	}); err != nil {
		return fmt.Errorf("drop the withdrawals of a stop: %w", err)
	}
	return nil
}
