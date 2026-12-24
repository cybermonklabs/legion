package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type ActorRoleBinding struct {
	ActorUID, Role, Session, BindingID, Thumbprint           string
	LauncherGeneration, ProcessGeneration, BindingGeneration int64
}

func (s *Store) ActorRoleBinding(ctx context.Context, uid, role string) (row ActorRoleBinding, err error) {
	row.ActorUID, row.Role = uid, role
	err = s.pool.QueryRow(ctx, `SELECT launcher_generation,process_generation,binding_generation,session,binding_id,thumbprint
		FROM actor_role_bindings WHERE actor_uid=$1 AND role=$2`, uid, role).
		Scan(&row.LauncherGeneration, &row.ProcessGeneration, &row.BindingGeneration, &row.Session, &row.BindingID, &row.Thumbprint)
	return
}

// Persist only while the exact registered launcher and actor generation are
// still held. Replay end and launcher replacement cannot carry a role into a
// different generation's active set.
func (s *Store) PutActorRoleBinding(ctx context.Context, owner ActorOwnerRecord, prior, next ActorRoleBinding) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, err := LockActorOwner(ctx, tx, owner.Key)
		if err != nil {
			return err
		}
		if current.ActorUID != owner.ActorUID || current.LauncherGeneration != owner.LauncherGeneration || current.IntendedState == "deleted" {
			return ErrActorOwnerChanged
		}
		var registered bool
		err = tx.QueryRow(ctx, `SELECT state='registered' FROM actor_bootstrap_uses WHERE actor_uid=$1 AND launcher_generation=$2 FOR SHARE`, owner.ActorUID, owner.LauncherGeneration).Scan(&registered)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !registered {
			return ErrActorOwnerChanged
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO actor_role_bindings(actor_uid,role,launcher_generation,process_generation,binding_generation,session,binding_id,thumbprint)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (actor_uid,role) DO UPDATE SET
			launcher_generation=excluded.launcher_generation,process_generation=excluded.process_generation,
			binding_generation=excluded.binding_generation,session=excluded.session,binding_id=excluded.binding_id,thumbprint=excluded.thumbprint
			WHERE actor_role_bindings.binding_generation=$9`, owner.ActorUID, next.Role, owner.LauncherGeneration, next.ProcessGeneration, next.BindingGeneration, next.Session, next.BindingID, next.Thumbprint, prior.BindingGeneration)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrActorOwnerChanged
		}
		return nil
	})
}
