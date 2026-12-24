package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"time"
)

func (s *Store) ControllerRescued(ctx context.Context, uid string) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM actor_controller_rescues WHERE actor_uid=$1)`, uid).Scan(&exists)
	return exists, err
}

func (s *Store) RecordControllerRescue(ctx context.Context, owner ActorOwnerRecord, receipt string) error {
	if receipt == "" || owner.Key.Kind != "controller" || owner.ActorUID == "" {
		return errors.New("controller rescue requires the exact actor and a confirmed copy receipt")
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, err := LockActorOwner(ctx, tx, owner.Key)
		if err != nil {
			return err
		}
		if current.Revision != owner.Revision || current.ActorUID != owner.ActorUID || current.Atespace != owner.Atespace ||
			current.Phase != "controller-rescue-stopped" {
			return ErrActorOwnerChanged
		}
		_, err = tx.Exec(ctx, `INSERT INTO actor_controller_rescues(actor_uid,project,atespace,receipt) VALUES ($1,$2,$3,$4)`, owner.ActorUID, owner.Key.Project, owner.Atespace, receipt)
		return err
	})
}

// ControllerQuietTx runs inside the transaction that records suspend intent.
// A wake either commits before this read or sees the recorded actor phase and
// writes its owed bit. An absent claim is never proof of a quiet controller.
func ControllerQuietTx(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64, now, before time.Time) (bool, error) {
	var quiet bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM claims c WHERE c.token=$1 AND c.generation=$2
		AND c.state IN ('ready','idle') AND NOT c.activity_background
		AND (c.activity_next_reminder_at IS NULL OR c.activity_next_reminder_at>$3)
		AND greatest(c.last_ready,c.last_turn_end)<=$4
		AND (c.last_turn_start IS NULL OR c.last_turn_start<=c.last_turn_end)
		AND (c.message_mark_at IS NULL OR c.message_mark_at<=c.last_turn_start)
		AND NOT EXISTS (SELECT 1 FROM pending_task_deliveries WHERE claim_token=c.token)
	)`, string(token), int64(generation), now, before).Scan(&quiet)
	return quiet, err
}
