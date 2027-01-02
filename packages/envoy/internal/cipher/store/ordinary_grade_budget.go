package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
)

const (
	ordinaryGradeRateLimit      = 15000
	ordinaryGradeReserveFloor   = 5000
	ordinaryGradeWriterCeiling  = 2000
	ordinaryGradeInFlightLimit  = 4
	ordinaryGradeForwardTimeout = 30 * time.Second
	ordinaryGradeResetGuard     = 5 * time.Second
	// ordinaryGradeLeaseLapse is how long past its deadline a lease that nobody settled still
	// counts as running. Its request has ended at the deadline, so a broker that has not settled
	// it by then died during the request.
	ordinaryGradeLeaseLapse = 30 * time.Second
)

// OrdinaryGradeRateReading comes from an authenticated GitHub core rate reading for the exact
// installation. ObservedAt is the upstream observation time and ResetAt identifies its rate window.
type OrdinaryGradeRateReading struct {
	InstallationID int64
	ResetAt        time.Time
	ObservedAt     time.Time
	Remaining      int
}

// OrdinaryGradeBudgetLease permits one forward, one roster read or one admission read. Use
// Deadline for the request and its response body. The slot stays occupied until
// FinishOrdinaryGradeBudget records completion, or until the lease is 30 seconds past Deadline: a
// broker that died during the request never settles it, so from then the lease counts as spent,
// without refund, and as finished at that moment.
type OrdinaryGradeBudgetLease struct {
	Deadline       time.Time
	installationID int64
	id             int64
}

// OrdinaryGradeBudgetError identifies a policy refusal by Reason: unverified_rate, reserve_floor,
// writer_ceiling or in_flight.
type OrdinaryGradeBudgetError struct {
	Reason string
}

func (e *OrdinaryGradeBudgetError) Error() string {
	return "ordinary grade GitHub budget: " + e.Reason
}

type ordinaryGradeBudget struct {
	resetAt        time.Time
	observedAt     time.Time
	lastFinishedAt *time.Time
	remaining      int
	forwards       int
	rosterReads    int
	closed         bool
}

// spent counts every lease of the window: the writer's forwards and the roster's reads.
func (b ordinaryGradeBudget) spent() int { return b.forwards + b.rosterReads }

func lockOrdinaryGradeBudget(ctx context.Context, tx pgx.Tx, installationID int64) (ordinaryGradeBudget, error) {
	var budget ordinaryGradeBudget
	err := tx.QueryRow(ctx, `
		select reset_at, observed_at, last_finished_at, remaining, forwards, roster_reads, closed
		from ordinary_grade_budgets where installation_id = $1 for update`, installationID,
	).Scan(&budget.resetAt, &budget.observedAt, &budget.lastFinishedAt, &budget.remaining, &budget.forwards, &budget.rosterReads, &budget.closed)
	return budget, err
}

// ordinaryGradeBudgetClockAndActive reads the database clock and counts the installation's
// running leases. It first settles each lease more than ordinaryGradeLeaseLapse past its deadline,
// which a broker that died during the request left: the lease stays spent, its slot is released,
// and budget records it as finished at the end of that lapse, so the next window still needs a
// reading taken after it. The caller holds the budget's row lock.
func ordinaryGradeBudgetClockAndActive(ctx context.Context, tx pgx.Tx, budget *ordinaryGradeBudget, installationID int64) (time.Time, int, error) {
	var lapsedUntil *time.Time
	if err := tx.QueryRow(ctx, `
		with lapsed as (
			delete from ordinary_grade_budget_leases
			where installation_id = $1 and forward_deadline < clock_timestamp() - $2::double precision * interval '1 second'
			returning forward_deadline)
		select max(forward_deadline) + $2::double precision * interval '1 second' from lapsed`,
		installationID, ordinaryGradeLeaseLapse.Seconds()).Scan(&lapsedUntil); err != nil {
		return time.Time{}, 0, err
	}
	if lapsedUntil != nil {
		if _, err := tx.Exec(ctx, `update ordinary_grade_budgets set last_finished_at = greatest(last_finished_at, $2) where installation_id = $1`,
			installationID, *lapsedUntil); err != nil {
			return time.Time{}, 0, err
		}
		if budget.lastFinishedAt == nil || lapsedUntil.After(*budget.lastFinishedAt) {
			budget.lastFinishedAt = lapsedUntil
		}
	}
	var now time.Time
	var active int
	err := tx.QueryRow(ctx, `select clock_timestamp(), count(*) from ordinary_grade_budget_leases where installation_id = $1`, installationID).Scan(&now, &active)
	return now, active, err
}

func (reading OrdinaryGradeRateReading) valid() bool {
	return reading.InstallationID > 0 && reading.Remaining >= 0 && reading.Remaining <= ordinaryGradeRateLimit &&
		!reading.ObservedAt.IsZero() && reading.ResetAt.Nanosecond() == 0 &&
		reading.ObservedAt.Before(reading.ResetAt) && !reading.ObservedAt.Before(reading.ResetAt.Add(-time.Hour))
}

func (reading OrdinaryGradeRateReading) currentAt(now time.Time) bool {
	return !reading.ObservedAt.After(now) && now.Before(reading.ResetAt)
}

// SeedOrdinaryGradeBudget opens a rate window from trusted installation evidence. In an open
// window a standalone reading may omit any previous reservation, so it can only lower the
// allowance and is discounted by the number already reserved. Rollover requires every previous
// lease to have finished, or to be 30 seconds past its deadline, and a reading after their
// completion and the prior reset.
func (s *Store) SeedOrdinaryGradeBudget(ctx context.Context, reading OrdinaryGradeRateReading) error {
	if !reading.valid() {
		return &OrdinaryGradeBudgetError{Reason: "unverified_rate"}
	}
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// arch: sends id=broker-pg-ordinary-grades in="Secrets broker" to="Postgres" via="Postgres wire protocol" crosses="Grade budgets, installation bindings, observations and imports" direction="two-way" when="BROKER_ORDINARY_GRADE_CONFIG_FILE"
		if _, err := tx.Exec(ctx, `
			insert into ordinary_grade_budgets (installation_id, reset_at, observed_at, remaining)
			values ($1, $2, $3, $4) on conflict (installation_id) do nothing`,
			reading.InstallationID, reading.ResetAt, reading.ObservedAt, reading.Remaining); err != nil {
			return err
		}
		budget, err := lockOrdinaryGradeBudget(ctx, tx, reading.InstallationID)
		if err != nil {
			return err
		}
		now, active, err := ordinaryGradeBudgetClockAndActive(ctx, tx, &budget, reading.InstallationID)
		if err != nil {
			return err
		}
		if !reading.currentAt(now) || now.Before(budget.observedAt) {
			return &OrdinaryGradeBudgetError{Reason: "unverified_rate"}
		}
		if reading.ResetAt.Equal(budget.resetAt) {
			if budget.closed {
				return &OrdinaryGradeBudgetError{Reason: "unverified_rate"}
			}
			remaining := min(budget.remaining, max(0, reading.Remaining-budget.spent()))
			_, err := tx.Exec(ctx, `
				update ordinary_grade_budgets set remaining = $2, observed_at = greatest(observed_at, $3)
				where installation_id = $1`, reading.InstallationID, remaining, reading.ObservedAt)
			return err
		}
		if reading.ResetAt.Before(budget.resetAt) || reading.ObservedAt.Before(budget.resetAt) ||
			(budget.lastFinishedAt != nil && !reading.ObservedAt.After(*budget.lastFinishedAt)) {
			return &OrdinaryGradeBudgetError{Reason: "unverified_rate"}
		}
		if active != 0 {
			return &OrdinaryGradeBudgetError{Reason: "in_flight"}
		}
		_, err = tx.Exec(ctx, `
			update ordinary_grade_budgets set reset_at = $2, observed_at = $3, remaining = $4,
				forwards = 0, roster_reads = 0, closed = false, last_finished_at = null where installation_id = $1`,
			reading.InstallationID, reading.ResetAt, reading.ObservedAt, reading.Remaining)
		return err
	})
}

// ReadOrdinaryGradeBudget reports the installation allowance and the writer's forwards left under
// its ceiling for an installation with a seeded rate window. Roster reads spend the allowance and
// not the writer's forwards. Each forward still needs a reservation.
func (s *Store) ReadOrdinaryGradeBudget(ctx context.Context, installationID int64) (remaining, writerRemaining int, err error) {
	err = s.Pool.QueryRow(ctx, `
		with db as (select clock_timestamp() as checked_at)
		select remaining, $2::int - forwards
		from ordinary_grade_budgets, db
		where installation_id = $1 and not closed
			and checked_at >= observed_at and checked_at < reset_at - $3::double precision * interval '1 second'`,
		installationID, ordinaryGradeWriterCeiling, ordinaryGradeResetGuard.Seconds()).Scan(&remaining, &writerRemaining)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, &OrdinaryGradeBudgetError{Reason: "unverified_rate"}
	}
	return remaining, writerRemaining, err
}

// ReserveOrdinaryGradeRosterBudget holds a slot for one roster read of a ref tip or a caller
// file. It spends the installation allowance under the same reserve floor and in-flight limit as
// a forward, and not the writer's forward ceiling, which is for the writer's own reads.
func (s *Store) ReserveOrdinaryGradeRosterBudget(ctx context.Context, installationID int64) (OrdinaryGradeBudgetLease, error) {
	return s.reserveOrdinaryGradeBudget(ctx, installationID, nil, true)
}

// ReserveOrdinaryGradeAdmissionBudget holds a slot for one GitHub read of an admission: the ref's
// activity, the caller file or the workflow. It spends the installation allowance as a roster read
// does, under the same reserve floor and in-flight limit as a forward and not the writer's forward
// ceiling, and the budget counts it with the roster's reads. Apply Deadline to the read and settle
// the lease even if that deadline passes before the caller can start.
func (s *Store) ReserveOrdinaryGradeAdmissionBudget(ctx context.Context, installationID int64) (OrdinaryGradeBudgetLease, error) {
	return s.reserveOrdinaryGradeBudget(ctx, installationID, nil, true)
}

// ReserveOrdinaryGradeObservationBudget orders a leg's authorization and debit
// against admission replacement. The caller sends only after this transaction commits.
func (s *Store) ReserveOrdinaryGradeObservationBudget(ctx context.Context, installationID int64, observation OrdinaryGradeObservationReservation) (OrdinaryGradeBudgetLease, error) {
	if observation.id == "" || observation.Admission.InstallationID != installationID {
		return OrdinaryGradeBudgetLease{}, ordinarygrade.ErrForwardDenied
	}
	return s.reserveOrdinaryGradeBudget(ctx, installationID, &observation, false)
}

// reserveOrdinaryGradeBudget spends one call of the installation allowance and holds a slot in one
// transaction. Unless allowanceOnly, the call is one of the writer's forwards, under its ceiling.
func (s *Store) reserveOrdinaryGradeBudget(ctx context.Context, installationID int64, observation *OrdinaryGradeObservationReservation, allowanceOnly bool) (OrdinaryGradeBudgetLease, error) {
	lease := OrdinaryGradeBudgetLease{installationID: installationID}
	var refusal error
	reserve := func(tx pgx.Tx) error {
		budget, err := lockOrdinaryGradeBudget(ctx, tx, installationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return &OrdinaryGradeBudgetError{Reason: "unverified_rate"}
		}
		if err != nil {
			return err
		}
		sampleStarted := time.Now()
		now, active, err := ordinaryGradeBudgetClockAndActive(ctx, tx, &budget, installationID)
		if err != nil {
			return err
		}
		if budget.closed || now.Before(budget.observedAt) {
			return &OrdinaryGradeBudgetError{Reason: "unverified_rate"}
		}
		life := min(ordinaryGradeForwardTimeout, budget.resetAt.Add(-ordinaryGradeResetGuard).Sub(now))
		if life <= 0 {
			refusal = &OrdinaryGradeBudgetError{Reason: "unverified_rate"}
			_, err := tx.Exec(ctx, `update ordinary_grade_budgets set closed = true where installation_id = $1`, installationID)
			return err
		}
		if observation != nil {
			var held bool
			if err := tx.QueryRow(ctx, `select exists (select from ordinary_grade_observations
				where admission_id = $1 and observation_id = $2 and reservation_id = $3 and expires_at = $4 and expires_at > $5)`,
				observation.Scope.AdmissionID, observation.Scope.ObservationID, observation.id, observation.ExpiresAt, now).Scan(&held); err != nil {
				return err
			}
			if !held {
				return ordinarygrade.ErrForwardDenied
			}
			life = min(life, observation.ExpiresAt.Sub(now))
		}
		switch {
		case budget.remaining <= ordinaryGradeReserveFloor:
			return &OrdinaryGradeBudgetError{Reason: "reserve_floor"}
		case !allowanceOnly && budget.forwards >= ordinaryGradeWriterCeiling:
			return &OrdinaryGradeBudgetError{Reason: "writer_ceiling"}
		case active >= ordinaryGradeInFlightLimit:
			return &OrdinaryGradeBudgetError{Reason: "in_flight"}
		}
		spend := `update ordinary_grade_budgets set forwards = forwards + 1, remaining = remaining - 1 where installation_id = $1`
		if allowanceOnly {
			spend = `update ordinary_grade_budgets set roster_reads = roster_reads + 1, remaining = remaining - 1 where installation_id = $1`
		}
		if _, err := tx.Exec(ctx, spend, installationID); err != nil {
			return err
		}
		lease.Deadline = sampleStarted.Add(life)
		return tx.QueryRow(ctx, `
			insert into ordinary_grade_budget_leases (installation_id, forward_number, earlier_active, forward_deadline)
			values ($1, $2, $3, $4) returning id`, installationID, budget.spent()+1, active, now.Add(life)).Scan(&lease.id)
	}
	var err error
	if observation == nil {
		err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, reserve)
	} else {
		err = s.withCurrentOrdinaryGradeAdmission(ctx, observation.Scope.AdmissionID, func(tx pgx.Tx, current ordinarygrade.InstallAdmission) error {
			if current != observation.Admission {
				return ordinarygrade.ErrForwardDenied
			}
			return reserve(tx)
		})
	}
	if err != nil {
		if lease.id != 0 {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			err = errors.Join(err, s.FinishOrdinaryGradeBudget(cleanup, lease, nil))
		}
		return OrdinaryGradeBudgetLease{}, err
	}
	if refusal != nil {
		return OrdinaryGradeBudgetLease{}, refusal
	}
	return lease, nil
}

// FinishOrdinaryGradeBudget releases a slot without refund after the outbound operation and
// body have ended. Pass nil without usable rate headers, including a failed forward. A reading
// must come from this lease's own request and can only lower its own installation and window's
// allowance; it is discounted by every forward or roster read reserved after it or alongside it.
// Repeating settlement has no effect, and so does a settlement after the lease counted as spent.
// An outstanding lease prevents the next window from opening until it is settled or 30 seconds
// past its deadline.
func (s *Store) FinishOrdinaryGradeBudget(ctx context.Context, lease OrdinaryGradeBudgetLease, reading *OrdinaryGradeRateReading) error {
	if lease.id <= 0 || lease.installationID <= 0 {
		return errors.New("invalid ordinary grade budget lease")
	}
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		budget, err := lockOrdinaryGradeBudget(ctx, tx, lease.installationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var forwardNumber, earlierActive int
		err = tx.QueryRow(ctx, `
			delete from ordinary_grade_budget_leases where installation_id = $1 and id = $2
			returning forward_number, earlier_active`, lease.installationID, lease.id).Scan(&forwardNumber, &earlierActive)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		if !budget.closed && reading != nil && reading.InstallationID == lease.installationID &&
			reading.ResetAt.Equal(budget.resetAt) && reading.valid() && reading.currentAt(now) {
			possiblyUncounted := earlierActive + budget.spent() - forwardNumber
			budget.remaining = min(budget.remaining, max(0, reading.Remaining-possiblyUncounted))
			if reading.ObservedAt.After(budget.observedAt) {
				budget.observedAt = reading.ObservedAt
			}
		}
		_, err = tx.Exec(ctx, `
			update ordinary_grade_budgets set remaining = $2, observed_at = $3, last_finished_at = greatest(last_finished_at, $4)
			where installation_id = $1`, lease.installationID, budget.remaining, budget.observedAt, now)
		return err
	})
}
