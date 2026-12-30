package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
)

const ordinaryGradeInstallColumns = `admission_id, install, actor, installation_id,
	protected_workflow, protected_workflow_ref, event_type, clearance_generation`

const ordinaryGradeInstallUnambiguousLatest = `not exists (
	select from ordinary_grade_installs other where other.run_uuid = ordinary_grade_installs.run_uuid
	and other.event_id <> ordinary_grade_installs.event_id and other.pushed_at >= ordinary_grade_installs.pushed_at
)`

var _ ordinarygrade.InstallStore = (*Store)(nil)

// ClaimOrdinaryGradeInstall creates one immutable claim for a verified install operation.
// An exact retry returns its original admission, even after a later install supersedes it.
func (s *Store) ClaimOrdinaryGradeInstall(ctx context.Context, claim ordinarygrade.InstallClaim) (ordinarygrade.InstallAdmission, error) {
	if !claim.Valid() {
		return ordinarygrade.InstallAdmission{}, ordinarygrade.ErrInstallUnverified
	}
	install := claim.Install
	var admission ordinarygrade.InstallAdmission
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := claimOrdinaryGradeRun(ctx, tx, install.InstallIdentity); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			insert into ordinary_grade_installs
				(run_uuid, operation_id, mode, repository_id, event_id, pushed_at, actor, install,
				installation_id, protected_workflow, protected_workflow_ref, event_type, clearance_generation)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			on conflict do nothing returning admission_id`,
			install.RunUUID, install.OperationKey(), string(install.Mode), install.RepositoryID, install.Push.EventID,
			install.Push.At(), claim.Actor, install, claim.InstallationID, claim.ProtectedWorkflow,
			claim.ProtectedWorkflowRef, claim.EventType, claim.ClearanceGeneration).Scan(&admission.AdmissionID)
		if err == nil {
			admission.InstallClaim = claim
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		admission, err = readOrdinaryGradeInstallOperation(ctx, tx, install.RunUUID, install.OperationKey())
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && admission.InstallClaim != claim) {
			return ordinarygrade.ErrInstallUnverified
		}
		return err
	})
	if err != nil {
		return ordinarygrade.InstallAdmission{}, err
	}
	return admission, nil
}

func claimOrdinaryGradeRun(ctx context.Context, tx pgx.Tx, identity ordinarygrade.InstallIdentity) error {
	args := []any{identity.RunUUID, identity.ExperimentID, identity.MLflowExperimentID, identity.Repository, identity.RepositoryID, identity.Ref}
	result, err := tx.Exec(ctx, `
		insert into ordinary_grade_install_bindings (run_uuid, experiment_id, mlflow_experiment_id, repository, repository_id, ref)
		values ($1, $2, $3, $4, $5, $6) on conflict do nothing`, args...)
	if err != nil || result.RowsAffected() == 1 {
		return err
	}
	var matches bool
	err = tx.QueryRow(ctx, `
		select exists (select from ordinary_grade_install_bindings
			where run_uuid = $1 and experiment_id = $2 and mlflow_experiment_id = $3
			and repository = $4 and repository_id = $5 and ref = $6)`, args...).Scan(&matches)
	if err == nil && !matches {
		return ordinarygrade.ErrInstallUnverified
	}
	return err
}

// FindOrdinaryGradeInstallOperation loads one claim by its exact run and operation, including history.
func (s *Store) FindOrdinaryGradeInstallOperation(ctx context.Context, runUUID, operationID string) (ordinarygrade.InstallAdmission, bool, error) {
	admission, err := readOrdinaryGradeInstallOperation(ctx, s.Pool, runUUID, operationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ordinarygrade.InstallAdmission{}, false, nil
	}
	return admission, err == nil, err
}

func readOrdinaryGradeInstallOperation(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, runUUID, operationID string) (ordinarygrade.InstallAdmission, error) {
	return scanOrdinaryGradeInstall(db.QueryRow(ctx, `select `+ordinaryGradeInstallColumns+`
		from ordinary_grade_installs where run_uuid = $1 and operation_id = $2`, runUUID, operationID))
}

// GetOrdinaryGradeInstall reads an admission by handle while its push is uniquely latest for the run.
func (s *Store) GetOrdinaryGradeInstall(ctx context.Context, admissionID string) (ordinarygrade.InstallAdmission, bool, error) {
	admission, err := scanOrdinaryGradeInstall(s.Pool.QueryRow(ctx, `select `+ordinaryGradeInstallColumns+`
		from ordinary_grade_installs where admission_id = $1 and `+ordinaryGradeInstallUnambiguousLatest, admissionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ordinarygrade.InstallAdmission{}, false, nil
	}
	return admission, err == nil, err
}

// ListOrdinaryGradeInstalls returns the unambiguously latest verified install per run, ordered by run UUID.
// An empty cursor starts from the beginning. Use the last run UUID to continue an enumeration.
func (s *Store) ListOrdinaryGradeInstalls(ctx context.Context, afterRunUUID string, limit int) ([]ordinarygrade.InstallAdmission, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("ordinary grade install page limit must be between 1 and 1000")
	}
	rows, err := s.Pool.Query(ctx, `select `+ordinaryGradeInstallColumns+` from ordinary_grade_installs
		where run_uuid > $1 and `+ordinaryGradeInstallUnambiguousLatest+` order by run_uuid limit $2`, afterRunUUID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ordinarygrade.InstallAdmission, error) {
		return scanOrdinaryGradeInstall(row)
	})
}

func scanOrdinaryGradeInstall(row interface{ Scan(...any) error }) (ordinarygrade.InstallAdmission, error) {
	var a ordinarygrade.InstallAdmission
	if err := row.Scan(&a.AdmissionID, &a.Install, &a.Actor, &a.InstallationID,
		&a.ProtectedWorkflow, &a.ProtectedWorkflowRef, &a.EventType, &a.ClearanceGeneration); err != nil {
		return ordinarygrade.InstallAdmission{}, err
	}
	if !a.InstallClaim.Valid() {
		return ordinarygrade.InstallAdmission{}, errors.New("stored ordinary grade install is invalid")
	}
	return a, nil
}
