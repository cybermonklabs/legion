package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
)

const (
	ordinaryGradeObservationScopeLimit    = 128 << 10
	ordinaryGradeObservationEnvelopeLimit = 4 << 20
)

// OrdinaryGradeObservation contains broker-only scope and evidence. ExpiresAt is the forwarding deadline.
type OrdinaryGradeObservation struct {
	Scope     ordinarygrade.ForwardScope
	Envelope  []byte
	ExpiresAt time.Time
}

// OrdinaryGradeObservationReservation holds one observation revision until it is settled or expires.
type OrdinaryGradeObservationReservation struct {
	OrdinaryGradeObservation
	Admission ordinarygrade.InstallAdmission
	id        string
}

// CheckOrdinaryGradeObservationScope validates a scope before it can take a roster slot.
func CheckOrdinaryGradeObservationScope(scope ordinarygrade.ForwardScope) error {
	if scope.ObservationID != "" || scope.BoundaryPosition != 1 {
		return ordinarygrade.ErrForwardDenied
	}
	scope.ObservationID = uuid.Nil.String()
	_, _, err := prepareOrdinaryGradeObservation(scope)
	return err
}

func prepareOrdinaryGradeObservation(scope ordinarygrade.ForwardScope) ([]byte, *ordinarygrade.Forward, error) {
	data, err := encodeOrdinaryGradeObservationScope(scope)
	if err != nil {
		return nil, nil, err
	}
	forward, err := ordinarygrade.NewForward(scope)
	return data, forward, err
}

// CreateScheduledOrdinaryGradeObservation also binds the ticket to its source's pending producer.
func (s *Store) CreateScheduledOrdinaryGradeObservation(ctx context.Context, scope ordinarygrade.ForwardScope, ticketExpiresAt time.Time, pending *ordinarygrade.PendingGrade) (OrdinaryGradeObservation, error) {
	if scope.ObservationID != "" || scope.BoundaryPosition != 1 || ticketExpiresAt.IsZero() {
		return OrdinaryGradeObservation{}, ordinarygrade.ErrForwardDenied
	}
	var pendingJSON []byte
	if pending != nil {
		if !pending.ValidAt(scope.Boundary.At, scope.Cutoff) {
			return OrdinaryGradeObservation{}, ordinarygrade.ErrForwardDenied
		}
		var err error
		pendingJSON, err = json.Marshal(pending)
		if err != nil {
			return OrdinaryGradeObservation{}, err
		}
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return OrdinaryGradeObservation{}, err
	}
	scope.ObservationID = id.String()
	data, f, err := prepareOrdinaryGradeObservation(scope)
	if err != nil {
		return OrdinaryGradeObservation{}, err
	}
	var obs OrdinaryGradeObservation
	err = s.withCurrentOrdinaryGradeAdmission(ctx, scope.AdmissionID, func(tx pgx.Tx, admission ordinarygrade.InstallAdmission) error {
		if !ordinaryGradeObservationMatches(scope, admission) {
			return ordinarygrade.ErrForwardDenied
		}
		obs, err = scanOrdinaryGradeObservation(tx.QueryRow(ctx, `with db as (select clock_timestamp() as checked_at)
			insert into ordinary_grade_observations (observation_id, admission_id, scope, envelope, expires_at, pending_grade)
			select $1, $2, $3, $4, least($5::timestamptz, checked_at + interval '15 minutes'), $6
			from db where $5 > checked_at
			returning scope, envelope, expires_at`, scope.ObservationID, scope.AdmissionID, data, f.InitialEnvelope(), ticketExpiresAt, pendingJSON))
		return err
	})
	if err != nil {
		return OrdinaryGradeObservation{}, err
	}
	return obs, nil
}

// ReadOrdinaryGradeNewestTickets returns the expiry of each listed admission's newest observation
// ticket, by admission ID. An admission with no ticket has no entry. Every ticket expires a fixed
// lifetime after the roster made it, so a later expiry is a later ticket. One query reads every
// admission, through the index on (admission_id, expires_at).
func (s *Store) ReadOrdinaryGradeNewestTickets(ctx context.Context, admissionIDs []string) (map[string]time.Time, error) {
	newest := make(map[string]time.Time, len(admissionIDs))
	if len(admissionIDs) == 0 {
		return newest, nil
	}
	rows, err := s.Pool.Query(ctx, `select a.admission_id, o.expires_at
		from unnest($1::text[]) as a (admission_id)
		cross join lateral (
			select expires_at from ordinary_grade_observations
			where admission_id = a.admission_id order by expires_at desc limit 1
		) o`, admissionIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var admissionID string
		var expiresAt time.Time
		if err := rows.Scan(&admissionID, &expiresAt); err != nil {
			return nil, err
		}
		newest[admissionID] = expiresAt
	}
	return newest, rows.Err()
}

// ReserveOrdinaryGradeObservation commits an exclusive reservation before returning any scope or evidence.
// A lost reservation is unavailable for the rest of the observation's forwarding lifetime.
// The admission's binding lock orders the latest-admission check with install inserts through their foreign key.
// The observation row lock makes expiry checks sample the clock after any wait for that row.
func (s *Store) ReserveOrdinaryGradeObservation(ctx context.Context, admissionID, observationID string) (OrdinaryGradeObservationReservation, error) {
	var r OrdinaryGradeObservationReservation
	err := s.withCurrentOrdinaryGradeAdmission(ctx, admissionID, func(tx pgx.Tx, admission ordinarygrade.InstallAdmission) error {
		if err := lockOrdinaryGradeObservation(ctx, tx, admissionID, observationID); err != nil {
			return err
		}
		r.Admission = admission
		var err error
		r.OrdinaryGradeObservation, err = scanOrdinaryGradeObservation(tx.QueryRow(ctx, `update ordinary_grade_observations
			set reservation_id = gen_random_uuid()::text
			where admission_id = $1 and observation_id = $2 and reservation_id is null and expires_at > clock_timestamp()
			returning scope, envelope, expires_at, reservation_id`,
			admissionID, observationID), &r.id)
		if err == nil && (r.Scope.ObservationID != observationID || !ordinaryGradeObservationMatches(r.Scope, admission)) {
			return ordinarygrade.ErrForwardDenied
		}
		return err
	})
	if err != nil {
		return OrdinaryGradeObservationReservation{}, err
	}
	return r, nil
}

// FinishOrdinaryGradeObservation commits the checked successor from the broker before it can publish its answer.
// The first successor that proves the continuation is kept for later observations.
func (s *Store) FinishOrdinaryGradeObservation(ctx context.Context, r OrdinaryGradeObservationReservation, successor []byte) error {
	f, err := ordinarygrade.NewForward(r.Scope)
	if err != nil {
		return err
	}
	if err := f.ValidateSuccessor(r.Envelope, successor); err != nil {
		return err
	}
	_, continuationErr := f.Continuation(successor)
	var producer *ordinarygrade.PendingGrade
	if grade, ok := f.Producer(successor); ok {
		producer = &grade
	}
	return s.settleOrdinaryGradeObservation(ctx, r, successor, continuationErr == nil, producer)
}

// AbortOrdinaryGradeObservation releases an exact reservation once the caller's operation has ended without advancing evidence.
func (s *Store) AbortOrdinaryGradeObservation(ctx context.Context, r OrdinaryGradeObservationReservation) error {
	return s.settleOrdinaryGradeObservation(ctx, r, nil, false, nil)
}

func ordinaryGradeContinuationMatches(scope ordinarygrade.ForwardScope, closed ordinarygrade.ForwardContinuation) bool {
	return scope.RepositoryID == closed.RepositoryID && scope.Ref == closed.Ref &&
		scope.Boundary == closed.Push && scope.BoundaryPosition == closed.Position &&
		!scope.Cutoff.Before(closed.Cutoff)
}

// ResumeOrdinaryGradeObservation binds an unused current ticket to the closed evidence of its predecessor.
func (s *Store) ResumeOrdinaryGradeObservation(ctx context.Context, admissionID, observationID, previousID string) (ordinarygrade.ForwardContinuation, error) {
	if !validOrdinaryGradeObservationHandle(observationID) || !validOrdinaryGradeObservationHandle(previousID) ||
		observationID == previousID {
		return ordinarygrade.ForwardContinuation{}, ordinarygrade.ErrForwardDenied
	}
	var continuation ordinarygrade.ForwardContinuation
	err := s.withCurrentOrdinaryGradeAdmission(ctx, admissionID, func(tx pgx.Tx, admission ordinarygrade.InstallAdmission) error {
		previous, err := scanOrdinaryGradeObservation(tx.QueryRow(ctx, `select scope, continuation_envelope, expires_at
			from ordinary_grade_observations where admission_id = $1 and observation_id = $2 and continuation_envelope is not null`,
			admissionID, previousID))
		if err != nil {
			return err
		}
		if previous.Scope.ObservationID != previousID || !ordinaryGradeObservationMatches(previous.Scope, admission) {
			return ordinarygrade.ErrForwardDenied
		}
		closed, err := ordinarygrade.NewForward(previous.Scope)
		if err != nil {
			return err
		}
		continuation, err = closed.Continuation(previous.Envelope)
		if err != nil {
			return err
		}
		if err := lockOrdinaryGradeObservation(ctx, tx, admissionID, observationID); err != nil {
			return err
		}
		var resumedFrom *string
		var reservationID *string
		current, err := scanOrdinaryGradeObservation(tx.QueryRow(ctx, `select scope, envelope, expires_at, resumed_from, reservation_id
			from ordinary_grade_observations where admission_id = $1 and observation_id = $2 and expires_at > clock_timestamp()`,
			admissionID, observationID), &resumedFrom, &reservationID)
		if err != nil {
			return err
		}
		if current.Scope.ObservationID != observationID || !ordinaryGradeObservationMatches(current.Scope, admission) ||
			current.Scope.Cutoff.Before(continuation.Cutoff) {
			return ordinarygrade.ErrForwardDenied
		}
		if resumedFrom != nil {
			if *resumedFrom != previousID || !ordinaryGradeContinuationMatches(current.Scope, continuation) {
				return ordinarygrade.ErrForwardDenied
			}
			return nil
		}
		f, err := ordinarygrade.NewForward(current.Scope)
		if err != nil || reservationID != nil || !bytes.Equal(current.Envelope, f.InitialEnvelope()) {
			return ordinarygrade.ErrForwardDenied
		}
		current.Scope.Boundary, current.Scope.BoundaryPosition = continuation.Push, continuation.Position
		f, err = ordinarygrade.NewForward(current.Scope)
		if err != nil {
			return err
		}
		scope, err := encodeOrdinaryGradeObservationScope(current.Scope)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update ordinary_grade_observations set scope = $3, envelope = $4, resumed_from = $5
			where admission_id = $1 and observation_id = $2`,
			admissionID, observationID, scope, f.InitialEnvelope(), previousID)
		return err
	})
	if err != nil {
		return ordinarygrade.ForwardContinuation{}, err
	}
	return continuation, nil
}

// settleOrdinaryGradeObservation releases the reservation with its successor. A producer that
// the successor verified is recorded for the admission's pending grade in the same transaction.
func (s *Store) settleOrdinaryGradeObservation(ctx context.Context, r OrdinaryGradeObservationReservation, successor []byte, closes bool, producer *ordinarygrade.PendingGrade) error {
	if r.id == "" || len(r.Envelope) == 0 || len(r.Envelope) > ordinaryGradeObservationEnvelopeLimit {
		return ordinarygrade.ErrForwardDenied
	}
	scope, err := encodeOrdinaryGradeObservationScope(r.Scope)
	if err != nil {
		return err
	}
	return s.withCurrentOrdinaryGradeAdmission(ctx, r.Scope.AdmissionID, func(tx pgx.Tx, _ ordinarygrade.InstallAdmission) error {
		if err := lockOrdinaryGradeObservation(ctx, tx, r.Scope.AdmissionID, r.Scope.ObservationID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update ordinary_grade_observations set
			reservation_id = null, envelope = coalesce($6::bytea, envelope),
			continuation_envelope = coalesce(continuation_envelope, case when $7 then $6::bytea end)
			where admission_id = $1 and observation_id = $2 and reservation_id = $3
			and scope = $4 and envelope = $5 and expires_at > clock_timestamp()`,
			r.Scope.AdmissionID, r.Scope.ObservationID, r.id, scope, r.Envelope, successor, closes)
		if err == nil && tag.RowsAffected() != 1 {
			return ordinarygrade.ErrForwardDenied
		}
		if err != nil || producer == nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into ordinary_grade_producers
			(admission_id, run_id, job_id, producer_attempt, push, completed_at)
			values ($1, $2, $3, $4, $5, $6)
			on conflict (admission_id, run_id, job_id, producer_attempt, push) do nothing`,
			r.Scope.AdmissionID, producer.RunID, producer.JobID, producer.ProducerAttempt, producer.Push, producer.CompletedAt)
		return err
	})
}

func (s *Store) withCurrentOrdinaryGradeAdmission(ctx context.Context, admissionID string, use func(pgx.Tx, ordinarygrade.InstallAdmission) error) error {
	if !validOrdinaryGradeObservationHandle(admissionID) {
		return ordinarygrade.ErrForwardDenied
	}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var run string
		if err := tx.QueryRow(ctx, `select binding.run_uuid from ordinary_grade_install_bindings binding
			join ordinary_grade_installs admission using (run_uuid) where admission.admission_id = $1
			for update of binding`, admissionID).Scan(&run); err != nil {
			return err
		}
		admission, err := scanOrdinaryGradeInstall(tx.QueryRow(ctx, `select `+ordinaryGradeInstallColumns+`
			from ordinary_grade_installs where admission_id = $1 and run_uuid = $2 and `+ordinaryGradeInstallCurrent,
			admissionID, run))
		if err != nil {
			return err
		}
		return use(tx, admission)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ordinarygrade.ErrForwardDenied
	}
	return err
}

func lockOrdinaryGradeObservation(ctx context.Context, tx pgx.Tx, admissionID, observationID string) error {
	if !validOrdinaryGradeObservationHandle(observationID) {
		return ordinarygrade.ErrForwardDenied
	}
	var found bool
	return tx.QueryRow(ctx, `select true from ordinary_grade_observations where admission_id = $1 and observation_id = $2 for update`,
		admissionID, observationID).Scan(&found)
}

func ordinaryGradeObservationMatches(scope ordinarygrade.ForwardScope, admission ordinarygrade.InstallAdmission) bool {
	install := admission.Install
	if scope.AdmissionID != admission.AdmissionID || scope.ExperimentID != install.ExperimentID ||
		scope.Repository != install.Repository || scope.RepositoryID != install.RepositoryID || scope.Ref != install.Ref ||
		scope.WorkflowID != install.WorkflowID || scope.CallerPath != install.CallerPath ||
		scope.CallerBlob != install.CallerBlob || scope.WorkflowSHA != install.WorkflowSHA ||
		scope.ProtectedWorkflow != admission.ProtectedWorkflow || scope.ProtectedWorkflowRef != admission.ProtectedWorkflowRef ||
		len(scope.GradingImages) != 1 || scope.GradingImages[0] != install.GradingImage {
		return false
	}
	if scope.BoundaryPosition > 1 {
		return scope.Boundary.At.After(install.Push.At())
	}
	return scope.Boundary.ID == strconv.FormatInt(install.Push.EventID, 10) && scope.Boundary.Before == install.Push.Before &&
		scope.Boundary.After == install.Push.After && scope.Boundary.Type == admission.EventType && scope.Boundary.At.Equal(install.Push.At())
}

func validOrdinaryGradeObservationHandle(id string) bool {
	return len(id) > 0 && len(id) <= 200 && !strings.ContainsRune(id, 0)
}

func encodeOrdinaryGradeObservationScope(scope ordinarygrade.ForwardScope) ([]byte, error) {
	data, err := json.Marshal(scope)
	if err != nil || len(data) > ordinaryGradeObservationScopeLimit {
		return nil, ordinarygrade.ErrForwardDenied
	}
	return data, nil
}

func scanOrdinaryGradeObservation(row pgx.Row, fields ...any) (OrdinaryGradeObservation, error) {
	var obs OrdinaryGradeObservation
	var scope []byte
	if err := row.Scan(append([]any{&scope, &obs.Envelope, &obs.ExpiresAt}, fields...)...); err != nil {
		return OrdinaryGradeObservation{}, err
	}
	if err := json.Unmarshal(scope, &obs.Scope); err != nil {
		return OrdinaryGradeObservation{}, err
	}
	obs.ExpiresAt = obs.ExpiresAt.UTC()
	return obs, nil
}

// OrdinaryGradeObservationSweepBatch is the most observations that one sweep of the broker's
// sweeper deletes (SweepOrdinaryGradeObservations).
const OrdinaryGradeObservationSweepBatch = 100

// SweepOrdinaryGradeObservations deletes, oldest first, up to limit expired observations that no
// reader can use any more, and returns how many it deleted. Every reader (reserve, settle, the
// budget's hold check, resume, import) asks for a current admission, and a ticket that has not
// expired can still be reserved, so only an expired observation goes. A superseded or retired
// admission is never current again, so each of its expired observations goes. A current admission
// keeps its newest ticket, which orders the roster (ReadOrdinaryGradeNewestTickets). Any other
// expired observation of a current admission goes when two things hold. First, it holds no
// closure, or its closure is superseded: an observation of the admission resumed from a closure
// of the admission that expires later than this observation. The writer resumes only from its
// journal's newest closure, so once it has resumed from a later closure it never names this one
// again. Second, it holds no pending grade, or its producer is settled: the admission has an
// import receipt for the same run, job, attempt and push, or an observation of the admission that
// expires later holds the same producer. The writer acknowledges an import only through the
// current roster's ticket, so it never acknowledges through this older ticket again. So, until a
// later push supersedes it or the writer retires it, a current admission keeps its newest ticket;
// the newest closure that an observation's resume names and every closure that expires after it,
// or every closure while no resume names one; and, for each producer with no receipt, the
// observation that holds it and expires last. An expired observation never becomes usable again,
// so the row of one that another transaction holds is skipped and goes at a later sweep.
func (s *Store) SweepOrdinaryGradeObservations(ctx context.Context, limit int) (int64, error) {
	if limit < 1 {
		return 0, errors.New("ordinary grade observation sweep limit must be positive")
	}
	tag, err := s.Pool.Exec(ctx, `delete from ordinary_grade_observations where observation_id in (
		select o.observation_id from ordinary_grade_observations o
		join ordinary_grade_installs on ordinary_grade_installs.admission_id = o.admission_id
		where o.expires_at <= statement_timestamp() and (not (`+ordinaryGradeInstallCurrent+`) or (
			o.expires_at < (select max(newest.expires_at) from ordinary_grade_observations newest
				where newest.admission_id = o.admission_id)
			and (o.continuation_envelope is null or exists (
				select from ordinary_grade_observations resumed
				join ordinary_grade_observations closed on closed.observation_id = resumed.resumed_from
				where resumed.admission_id = o.admission_id and closed.admission_id = o.admission_id
					and closed.continuation_envelope is not null and closed.expires_at > o.expires_at))
			and (o.pending_grade is null or exists (
				select from ordinary_grade_imports imported
				where imported.admission_id = o.admission_id
					and imported.run_id = (o.pending_grade->>'run_id')::bigint
					and imported.job_id = (o.pending_grade->>'job_id')::bigint
					and imported.producer_attempt = (o.pending_grade->>'producer_attempt')::bigint
					and imported.push = o.pending_grade->>'push') or exists (
				select from ordinary_grade_observations later
				where later.admission_id = o.admission_id and later.expires_at > o.expires_at
					and (later.pending_grade->>'run_id')::bigint = (o.pending_grade->>'run_id')::bigint
					and (later.pending_grade->>'job_id')::bigint = (o.pending_grade->>'job_id')::bigint
					and (later.pending_grade->>'producer_attempt')::bigint = (o.pending_grade->>'producer_attempt')::bigint
					and later.pending_grade->>'push' = o.pending_grade->>'push'))))
		order by o.expires_at limit $1
		for update of o skip locked)`, limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
