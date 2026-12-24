package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrActorOwnerChanged = errors.New("actor owner record changed")

type ActorOwnerKey struct {
	Project, Kind, Key string
}

type ActorOwnerRecord struct {
	Key                                                                ActorOwnerKey
	Tree, Atespace, ActorName, ActorUID                                string
	IntendedState, TransitionID, Phase                                 string
	RecoveryGeneration, LauncherGeneration, LastActivationAllowed      int64
	StartTokenHash                                                     []byte
	OwedWake                                                           bool
	MaintenanceOperation                                               *string
	OldExecution, OldWorker, OldNode                                   string
	OldWorkerPod, OldWorkerPodUID, OldWorkerNamespace, OldNodeInstance string
	RecoveryCause                                                      string
	RecoveryFirstFailureAt, RecoveryNextAttemptAt                      *time.Time
	RecoveryAttempts                                                   int
	ThawedAt                                                           *time.Time
	Revision                                                           int64
}

const actorOwnerColumns = `project, owner_kind, owner_key, tree, atespace, actor_name, coalesce(actor_uid, ''),
	intended_state, transition_id, phase, recovery_generation, launcher_generation, last_activation_allowed,
	start_token_hash, owed_wake, maintenance_operation, old_execution, old_worker, old_node,
	recovery_first_failure_at, recovery_next_attempt_at, recovery_attempts, revision,
	old_worker_pod, old_worker_pod_uid, old_worker_namespace, old_node_instance, recovery_cause, thawed_at`

const actorOwnerSelect = `select ` + actorOwnerColumns + ` from actor_owner_records`
const actorOwnerWhere = ` where project = $1 and owner_kind = $2 and owner_key = $3`

func readActorOwner(row interface{ Scan(...any) error }) (r ActorOwnerRecord, err error) {
	err = row.Scan(&r.Key.Project, &r.Key.Kind, &r.Key.Key, &r.Tree, &r.Atespace, &r.ActorName, &r.ActorUID,
		&r.IntendedState, &r.TransitionID, &r.Phase, &r.RecoveryGeneration, &r.LauncherGeneration, &r.LastActivationAllowed,
		&r.StartTokenHash, &r.OwedWake, &r.MaintenanceOperation, &r.OldExecution, &r.OldWorker, &r.OldNode,
		&r.RecoveryFirstFailureAt, &r.RecoveryNextAttemptAt, &r.RecoveryAttempts, &r.Revision,
		&r.OldWorkerPod, &r.OldWorkerPodUID, &r.OldWorkerNamespace, &r.OldNodeInstance, &r.RecoveryCause, &r.ThawedAt)
	return r, err
}

// ReserveActorOwner durably picks the name before any call to create the actor.
func (s *Store) ReserveActorOwner(ctx context.Context, initial ActorOwnerRecord) (r ActorOwnerRecord, err error) {
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into actor_owner_records
			(project, owner_kind, owner_key, tree, atespace, actor_name, intended_state, transition_id,
			 phase, recovery_generation, launcher_generation)
			select $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11
			where $2 = 'controller' or exists (select 1 from issues where key = $3 and lower(project) = $1)
			on conflict (project, owner_kind, owner_key) do nothing`, initial.Key.Project, initial.Key.Kind,
			initial.Key.Key, initial.Tree, initial.Atespace, initial.ActorName, initial.IntendedState,
			initial.TransitionID, initial.Phase, initial.RecoveryGeneration, initial.LauncherGeneration)
		if err != nil {
			return err
		}
		r, err = LockActorOwner(ctx, tx, initial.Key)
		return err
	})
	return r, err
}

func (s *Store) ActorOwner(ctx context.Context, k ActorOwnerKey) (ActorOwnerRecord, error) {
	return readActorOwner(s.pool.QueryRow(ctx, actorOwnerSelect+actorOwnerWhere, k.Project, k.Kind, k.Key))
}

func (s *Store) ActorOwnerByUID(ctx context.Context, project, uid string) (ActorOwnerRecord, error) {
	return readActorOwner(s.pool.QueryRow(ctx, actorOwnerSelect+` where project=$1 and actor_uid=$2`, project, uid))
}

func (s *Store) ActorOwnerByStartToken(ctx context.Context, project string, hash []byte) (ActorOwnerRecord, error) {
	return readActorOwner(s.pool.QueryRow(ctx, actorOwnerSelect+` where project=$1 and start_token_hash=$2`, project, hash))
}

func (s *Store) ActorOwners(ctx context.Context, project string) ([]ActorOwnerRecord, error) {
	return readActorOwners(ctx, s.pool, project)
}

func ActorOwnersTx(ctx context.Context, tx pgx.Tx, project string) ([]ActorOwnerRecord, error) {
	return readActorOwners(ctx, tx, project)
}

func readActorOwners(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, project string) ([]ActorOwnerRecord, error) {
	rows, err := db.Query(ctx, actorOwnerSelect+` where project=$1 order by owner_kind, owner_key`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var owners []ActorOwnerRecord
	for rows.Next() {
		r, err := readActorOwner(rows)
		if err != nil {
			return nil, err
		}
		owners = append(owners, r)
	}
	return owners, rows.Err()
}

func LockActorOwner(ctx context.Context, tx pgx.Tx, k ActorOwnerKey) (ActorOwnerRecord, error) {
	return readActorOwner(tx.QueryRow(ctx, actorOwnerSelect+actorOwnerWhere+` for update`, k.Project, k.Kind, k.Key))
}

// UpdateActorOwner fails if another writer has changed the row since prior was read.
// UID may be filled once for a reservation, but never changed on an assigned row.
func UpdateActorOwner(ctx context.Context, tx pgx.Tx, prior, next ActorOwnerRecord) error {
	if prior.Key != next.Key || prior.ActorName != next.ActorName || prior.Atespace != next.Atespace || prior.Tree != next.Tree ||
		(prior.ActorUID != "" && prior.ActorUID != next.ActorUID) {
		return ErrActorOwnerChanged
	}
	tag, err := tx.Exec(ctx, `update actor_owner_records set actor_uid=nullif($6,''), intended_state=$7, transition_id=$8,
		phase=$9, recovery_generation=$10, launcher_generation=$11, last_activation_allowed=$12, start_token_hash=$13,
		owed_wake=$14, maintenance_operation=$15, old_execution=$16, old_worker=$17, old_node=$18,
		recovery_first_failure_at=$19, recovery_next_attempt_at=$20, recovery_attempts=$21, revision=revision+1,
		old_worker_pod=$22, old_worker_pod_uid=$23, old_worker_namespace=$24, old_node_instance=$25, recovery_cause=$26, thawed_at=$27`+
		actorOwnerWhere+` and revision=$4 and actor_name=$5`, prior.Key.Project, prior.Key.Kind, prior.Key.Key,
		prior.Revision, prior.ActorName, next.ActorUID, next.IntendedState, next.TransitionID, next.Phase,
		next.RecoveryGeneration, next.LauncherGeneration, next.LastActivationAllowed, next.StartTokenHash,
		next.OwedWake, next.MaintenanceOperation, next.OldExecution, next.OldWorker, next.OldNode,
		next.RecoveryFirstFailureAt, next.RecoveryNextAttemptAt, next.RecoveryAttempts,
		next.OldWorkerPod, next.OldWorkerPodUID, next.OldWorkerNamespace, next.OldNodeInstance, next.RecoveryCause, next.ThawedAt)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrActorOwnerChanged
	}
	return err
}

func (s *Store) ChangeActorOwner(ctx context.Context, prior, next ActorOwnerRecord) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return UpdateActorOwner(ctx, tx, prior, next)
	})
}

func (s *Store) ForgetDeletedActorOwner(ctx context.Context, r ActorOwnerRecord) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from actor_owner_records`+actorOwnerWhere+
			` and revision=$4 and actor_uid=$5 and intended_state='deleted'`, r.Key.Project, r.Key.Kind, r.Key.Key, r.Revision, r.ActorUID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrActorOwnerChanged
		}
		return err
	})
}

func (s *Store) ActorOwnerRepository(ctx context.Context, k ActorOwnerKey) (string, error) {
	if k.Kind != "issue" {
		return "", nil
	}
	var repo string
	err := s.pool.QueryRow(ctx, `select github_repo from issues where key = $1 and lower(project) = $2`, k.Key, k.Project).Scan(&repo)
	return repo, err
}
