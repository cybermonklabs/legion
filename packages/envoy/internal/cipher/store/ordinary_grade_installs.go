package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
)

const ordinaryGradeInstallColumns = `admission_id, install, actor, installation_id,
	protected_workflow, protected_workflow_ref, event_type`

// ordinaryGradeInstallLatest selects an admission whose push is the run's unambiguous latest: no
// other admission of the run, with another event, was pushed at the same time or later. An
// admission it does not select is superseded.
const ordinaryGradeInstallLatest = `not exists (
	select from ordinary_grade_installs other where other.run_uuid = ordinary_grade_installs.run_uuid
	and other.event_id <> ordinary_grade_installs.event_id and other.pushed_at >= ordinary_grade_installs.pushed_at
)`

// ordinaryGradeInstallCurrent selects an admission whose push is the run's unambiguous latest
// (ordinaryGradeInstallLatest) and that the writer has not retired.
const ordinaryGradeInstallCurrent = ordinaryGradeInstallLatest + ` and not exists (
	select from ordinary_grade_install_retirements retired where retired.admission_id = ordinary_grade_installs.admission_id
)`

var _ ordinarygrade.InstallStore = (*Store)(nil)

// ClaimOrdinaryGradeInstall creates one immutable claim for a verified install operation.
// Every claim for a run waits on the run's binding row, so claims for one run take turns.
// A retry of a stored operation (sameOrdinaryGradeInstall) returns its original admission, with
// its original actor, even after a later install supersedes it; the same operation with any other
// fact is refused. A new operation is refused unless its push is strictly later than the push of
// every stored admission of its run, so a run never holds two admissions that hide each other.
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
		if _, err := tx.Exec(ctx, `select from ordinary_grade_install_bindings where run_uuid = $1 for update`, install.RunUUID); err != nil {
			return err
		}
		prior, err := readOrdinaryGradeInstallOperation(ctx, tx, install.RunUUID, install.OperationKey())
		if err == nil {
			if !sameOrdinaryGradeInstall(prior.InstallClaim, claim) {
				return ordinarygrade.ErrInstallUnverified
			}
			admission = prior
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var superseded bool
		if err := tx.QueryRow(ctx, `select exists (select from ordinary_grade_installs where run_uuid = $1 and pushed_at >= $2)`,
			install.RunUUID, install.Push.At()).Scan(&superseded); err != nil {
			return err
		}
		if superseded {
			return ordinarygrade.ErrInstallUnverified
		}
		err = tx.QueryRow(ctx, `
			insert into ordinary_grade_installs
				(run_uuid, operation_id, mode, repository_id, event_id, pushed_at, actor, install,
				installation_id, protected_workflow, protected_workflow_ref, event_type)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			on conflict do nothing returning admission_id`,
			install.RunUUID, install.OperationKey(), string(install.Mode), install.RepositoryID, install.Push.EventID,
			install.Push.At(), claim.Actor, install, claim.InstallationID, claim.ProtectedWorkflow,
			claim.ProtectedWorkflowRef, claim.EventType).Scan(&admission.AdmissionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ordinarygrade.ErrInstallUnverified
		}
		if err == nil {
			admission.InstallClaim = claim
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

// sameOrdinaryGradeInstall reports whether claim retries the stored claim prior: every fact is the
// same, and the actor is the same one, or one that acts for the same operator from another
// session, as an installer's retry after it lost the answer does. The engine has checked that the
// retry's actor is a configured installer now.
func sameOrdinaryGradeInstall(prior, claim ordinarygrade.InstallClaim) bool {
	if prior.Actor.Operator != "" && prior.Actor.Operator == claim.Actor.Operator {
		prior.Actor, claim.Actor = ordinarygrade.InstallActor{}, ordinarygrade.InstallActor{}
	}
	return prior == claim
}

func readOrdinaryGradeInstallOperation(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, runUUID, operationID string) (ordinarygrade.InstallAdmission, error) {
	return scanOrdinaryGradeInstall(db.QueryRow(ctx, `select `+ordinaryGradeInstallColumns+`
		from ordinary_grade_installs where run_uuid = $1 and operation_id = $2`, runUUID, operationID))
}

// GetOrdinaryGradeInstall reads an admission by handle while it is current: its push is uniquely
// latest for the run and the writer has not retired it.
func (s *Store) GetOrdinaryGradeInstall(ctx context.Context, admissionID string) (ordinarygrade.InstallAdmission, bool, error) {
	admission, err := scanOrdinaryGradeInstall(s.Pool.QueryRow(ctx, `select `+ordinaryGradeInstallColumns+`
		from ordinary_grade_installs where admission_id = $1 and `+ordinaryGradeInstallCurrent, admissionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ordinarygrade.InstallAdmission{}, false, nil
	}
	return admission, err == nil, err
}

// ListOrdinaryGradeInstalls returns each run's current admission, ordered by run UUID.
// An empty cursor starts from the beginning. Use the last run UUID to continue an enumeration.
func (s *Store) ListOrdinaryGradeInstalls(ctx context.Context, afterRunUUID string, limit int) ([]ordinarygrade.InstallAdmission, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("ordinary grade install page limit must be between 1 and 1000")
	}
	rows, err := s.Pool.Query(ctx, `select `+ordinaryGradeInstallColumns+` from ordinary_grade_installs
		where run_uuid > $1 and `+ordinaryGradeInstallCurrent+` order by run_uuid limit $2`, afterRunUUID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ordinarygrade.InstallAdmission, error) {
		return scanOrdinaryGradeInstall(row)
	})
}

// RetireOrdinaryGradeInstall records that the writer retired a stored admission, once its run
// has ended. A retired admission is never current again. Retiring it again changes nothing.
// An unknown admission is refused with ordinarygrade.ErrInstallUnverified.
func (s *Store) RetireOrdinaryGradeInstall(ctx context.Context, admissionID string) error {
	if !validOrdinaryGradeObservationHandle(admissionID) {
		return ordinarygrade.ErrInstallUnverified
	}
	tag, err := s.Pool.Exec(ctx, `insert into ordinary_grade_install_retirements (admission_id)
		select admission_id from ordinary_grade_installs where admission_id = $1
		on conflict (admission_id) do nothing`, admissionID)
	if err != nil || tag.RowsAffected() == 1 {
		return err
	}
	var known bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from ordinary_grade_installs where admission_id = $1)`, admissionID).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ordinarygrade.ErrInstallUnverified
	}
	return nil
}

var (
	// ErrOrdinaryGradeInstallUnknown is a retire request whose run has no stored admission with
	// the install push it names.
	ErrOrdinaryGradeInstallUnknown = errors.New("no stored ordinary grade admission of the run has that install push")
	// ErrOrdinaryGradeInstallAmbiguous is a retire request whose run has more than one stored
	// admission with the install push it names, as after a force-push back to an earlier commit.
	ErrOrdinaryGradeInstallAmbiguous = errors.New("more than one stored ordinary grade admission of the run has that install push")
	// ErrOrdinaryGradeInstallSuperseded is a retire request whose run has one stored admission
	// with the install push it names, holding no request, and a later push of the run superseded
	// it. No roster lists a superseded admission, so the writer would never see a request on it.
	ErrOrdinaryGradeInstallSuperseded = errors.New("a later push of the run superseded the stored admission with that install push")
)

// OrdinaryGradeRetireRequest is a configured installer's stored request that the writer retire an
// admission: the install push it named, the person it acted for, and when the broker stored it.
type OrdinaryGradeRetireRequest struct {
	AdmissionID string
	Push        string
	Operator    string
	RequestedAt time.Time
}

// RequestOrdinaryGradeRetirement stores a configured installer's request that the writer retire
// the stored admission of runUUID whose install push ends at push. It records operator, the person
// the installer acted for, and the time in whole seconds. A request for an admission that already
// has one changes nothing and returns the stored request, whoever asks and whatever push of the
// run came since: a stored request is never changed or withdrawn. No match is
// ErrOrdinaryGradeInstallUnknown, and more than one is ErrOrdinaryGradeInstallAmbiguous. One match
// that holds no request and that a later push of its run superseded (ordinaryGradeInstallLatest)
// is ErrOrdinaryGradeInstallSuperseded: no roster lists it, so the writer would never see the
// request. None of the three stores anything. A match the writer retired but that is still its
// run's latest admission takes the request as any other. The request waits on the run's binding
// row, as a claim does, so it sees every admission of the run that committed, and no later push
// of the run is admitted while it decides.
func (s *Store) RequestOrdinaryGradeRetirement(ctx context.Context, runUUID, push, operator string) (OrdinaryGradeRetireRequest, error) {
	if operator == "" {
		return OrdinaryGradeRetireRequest{}, errors.New("an ordinary grade retire request names no operator")
	}
	var request OrdinaryGradeRetireRequest
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select from ordinary_grade_install_bindings where run_uuid = $1 for update`, runUUID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select admission_id from ordinary_grade_installs
			where run_uuid = $1 and install->'push'->>'after' = $2 order by admission_id limit 2`, runUUID, push)
		if err != nil {
			return err
		}
		matches, err := pgx.CollectRows(rows, pgx.RowTo[string])
		switch {
		case err != nil:
			return err
		case len(matches) == 0:
			return ErrOrdinaryGradeInstallUnknown
		case len(matches) > 1:
			return ErrOrdinaryGradeInstallAmbiguous
		}
		var held, latest bool
		if err := tx.QueryRow(ctx, `select retire_requested_push is not null, `+ordinaryGradeInstallLatest+`
			from ordinary_grade_installs where admission_id = $1`, matches[0]).Scan(&held, &latest); err != nil {
			return err
		}
		if !held && !latest {
			return ErrOrdinaryGradeInstallSuperseded
		}
		if _, err := tx.Exec(ctx, `update ordinary_grade_installs
			set retire_requested_push = $2, retire_requested_by = $3, retire_requested_at = date_trunc('second', now())
			where admission_id = $1 and retire_requested_push is null`, matches[0], push, operator); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select admission_id, retire_requested_push, retire_requested_by, retire_requested_at
			from ordinary_grade_installs where admission_id = $1`, matches[0]).
			Scan(&request.AdmissionID, &request.Push, &request.Operator, &request.RequestedAt)
	})
	if err != nil {
		return OrdinaryGradeRetireRequest{}, err
	}
	request.RequestedAt = request.RequestedAt.UTC()
	return request, nil
}

// ReadOrdinaryGradeRetireRequests returns the stored retire request of each named admission that
// has one, keyed by admission.
func (s *Store) ReadOrdinaryGradeRetireRequests(ctx context.Context, admissionIDs []string) (map[string]OrdinaryGradeRetireRequest, error) {
	rows, err := s.Pool.Query(ctx, `select admission_id, retire_requested_push, retire_requested_by, retire_requested_at
		from ordinary_grade_installs where admission_id = any($1) and retire_requested_push is not null`, admissionIDs)
	if err != nil {
		return nil, err
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrdinaryGradeRetireRequest, error) {
		var request OrdinaryGradeRetireRequest
		err := row.Scan(&request.AdmissionID, &request.Push, &request.Operator, &request.RequestedAt)
		request.RequestedAt = request.RequestedAt.UTC()
		return request, err
	})
	if err != nil {
		return nil, err
	}
	requests := make(map[string]OrdinaryGradeRetireRequest, len(stored))
	for _, request := range stored {
		requests[request.AdmissionID] = request
	}
	return requests, nil
}

func scanOrdinaryGradeInstall(row interface{ Scan(...any) error }) (ordinarygrade.InstallAdmission, error) {
	var a ordinarygrade.InstallAdmission
	if err := row.Scan(&a.AdmissionID, &a.Install, &a.Actor, &a.InstallationID,
		&a.ProtectedWorkflow, &a.ProtectedWorkflowRef, &a.EventType); err != nil {
		return ordinarygrade.InstallAdmission{}, err
	}
	if !a.InstallClaim.Valid() {
		return ordinarygrade.InstallAdmission{}, errors.New("stored ordinary grade install is invalid")
	}
	return a, nil
}
