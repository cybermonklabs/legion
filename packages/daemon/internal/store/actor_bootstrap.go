package store

import (
	"context"
	"crypto/subtle"
	"errors"

	"github.com/jackc/pgx/v5"
)

var ErrActorBootstrapRefused = errors.New("actor start token refused")

const (
	ActorBootstrapConsumed   = "consumed"
	ActorBootstrapRegistered = "registered"
	ActorBootstrapRevoking   = "revoking"
	ActorBootstrapEnded      = "ended"
	ActorBootstrapReset      = "reset"
)

type ActorBootstrapUse struct {
	Key                          ActorOwnerKey
	ActorUID                     string
	Generation                   int64
	Hash                         [32]byte
	Thumbprint, BindingID, State string
}

// ConsumeActorBootstrap matches the owner before it consumes or revokes any
// token. A project or actor presenting another actor's token changes nothing.
func ConsumeActorBootstrap(ctx context.Context, tx pgx.Tx, key ActorOwnerKey, uid string, hash [32]byte, thumbprint string) (ActorBootstrapUse, bool, error) {
	owner, err := LockActorOwner(ctx, tx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return ActorBootstrapUse{}, false, ErrActorBootstrapRefused
	}
	if err != nil {
		return ActorBootstrapUse{}, false, err
	}
	if owner.ActorUID != uid || owner.IntendedState == "deleted" {
		return ActorBootstrapUse{}, false, ErrActorBootstrapRefused
	}
	use := ActorBootstrapUse{Key: key, ActorUID: uid, Hash: hash}
	err = tx.QueryRow(ctx, `SELECT launcher_generation, thumbprint, binding_id, state
		FROM actor_bootstrap_uses WHERE token_hash=$1 AND project=$2 AND owner_kind=$3 AND owner_key=$4 AND actor_uid=$5 FOR UPDATE`,
		hash[:], key.Project, key.Kind, key.Key, uid).Scan(&use.Generation, &use.Thumbprint, &use.BindingID, &use.State)
	if err == nil {
		if use.State == ActorBootstrapConsumed || use.State == ActorBootstrapRegistered {
			if err := ChangeActorBootstrapUse(ctx, tx, use, ActorBootstrapRevoking, ""); err != nil {
				return use, false, err
			}
			use.State = ActorBootstrapRevoking
		}
		return use, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return use, false, err
	}
	if subtle.ConstantTimeCompare(owner.StartTokenHash, hash[:]) != 1 {
		return use, false, ErrActorBootstrapRefused
	}
	use.Generation, use.Thumbprint, use.State = owner.LauncherGeneration, thumbprint, ActorBootstrapConsumed
	_, err = tx.Exec(ctx, `INSERT INTO actor_bootstrap_uses (token_hash,project,owner_kind,owner_key,actor_uid,launcher_generation,thumbprint,state)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, hash[:], key.Project, key.Kind, key.Key, uid, use.Generation, thumbprint, use.State)
	if err != nil {
		return use, false, err
	}
	next := owner
	next.StartTokenHash = nil
	return use, true, UpdateActorOwner(ctx, tx, owner, next)
}

func ChangeActorBootstrapUse(ctx context.Context, tx pgx.Tx, use ActorBootstrapUse, state, bindingID string) error {
	changed, err := tx.Exec(ctx, `UPDATE actor_bootstrap_uses SET state=$1,binding_id=COALESCE(NULLIF($2,''),binding_id)
		WHERE token_hash=$3 AND actor_uid=$4 AND launcher_generation=$5 AND state=$6`, state, bindingID, use.Hash[:], use.ActorUID, use.Generation, use.State)
	if err != nil {
		return err
	}
	if changed.RowsAffected() != 1 {
		return ErrActorOwnerChanged
	}
	return nil
}

// PendingActorBootstraps returns only incomplete retirements, not merely a
// consumed token that may still be in its original registration call.
func (s *Store) PendingActorBootstraps(ctx context.Context, key ActorOwnerKey) ([]ActorBootstrapUse, error) {
	rows, err := s.pool.Query(ctx, `SELECT token_hash,actor_uid,launcher_generation,thumbprint,binding_id,state
		FROM actor_bootstrap_uses WHERE project=$1 AND owner_kind=$2 AND owner_key=$3 AND state IN ('revoking','ended')
		ORDER BY launcher_generation`, key.Project, key.Kind, key.Key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActorBootstrapUse
	for rows.Next() {
		use := ActorBootstrapUse{Key: key}
		var hash []byte
		if err := rows.Scan(&hash, &use.ActorUID, &use.Generation, &use.Thumbprint, &use.BindingID, &use.State); err != nil {
			return nil, err
		}
		copy(use.Hash[:], hash)
		out = append(out, use)
	}
	return out, rows.Err()
}

func (s *Store) ActorLauncherBinding(ctx context.Context, uid string, generation int64) (bindingID, thumbprint string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT binding_id,thumbprint FROM actor_bootstrap_uses
		WHERE actor_uid=$1 AND launcher_generation=$2 AND state='registered'`, uid, generation).Scan(&bindingID, &thumbprint)
	return
}
