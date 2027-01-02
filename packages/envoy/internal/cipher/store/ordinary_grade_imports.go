package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
)

// AcknowledgeOrdinaryGradeImport saves the authenticated writer's receipt for the exact
// pending producer bound at ticket creation. Ticket expiration ends forwarding only: the sweeper
// keeps an expired ticket's pending grade until the admission has a receipt for that producer or a
// later ticket holds the same producer (SweepOrdinaryGradeObservations), and a swept ticket is
// refused. The same receipt again changes nothing. A receipt for the same producer with another
// journal sequence, generation or digest is refused with ordinarygrade.ErrGradeImportConflict and
// changes nothing.
func (s *Store) AcknowledgeOrdinaryGradeImport(ctx context.Context, admissionID, observationID string, receipt ordinarygrade.GradeImportReceipt) error {
	if !validOrdinaryGradeObservationHandle(observationID) || !receipt.ValidJournalReference() {
		return ordinarygrade.ErrForwardDenied
	}
	return s.withCurrentOrdinaryGradeAdmission(ctx, admissionID, func(tx pgx.Tx, _ ordinarygrade.InstallAdmission) error {
		var pending []byte
		err := tx.QueryRow(ctx, `select pending_grade from ordinary_grade_observations
			where admission_id = $1 and observation_id = $2 and pending_grade is not null`, admissionID, observationID).Scan(&pending)
		if errors.Is(err, pgx.ErrNoRows) {
			return ordinarygrade.ErrForwardDenied
		}
		if err != nil {
			return err
		}
		grade := receipt.PendingGrade
		var expected ordinarygrade.PendingGrade
		if json.Unmarshal(pending, &expected) != nil || !expected.SameJob(grade) || !expected.CompletedAt.Equal(grade.CompletedAt) {
			return ordinarygrade.ErrForwardDenied
		}
		tag, err := tx.Exec(ctx, `insert into ordinary_grade_imports
			(admission_id, run_id, job_id, producer_attempt, push, journal_sequence, journal_generation, journal_digest)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
			on conflict (admission_id, run_id, job_id, producer_attempt, push) do nothing`,
			admissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push,
			receipt.JournalSequence, receipt.JournalGeneration, receipt.JournalDigest)
		if err != nil || tag.RowsAffected() == 1 {
			return err
		}
		var stored ordinarygrade.GradeImportReceipt
		if err := tx.QueryRow(ctx, `select journal_sequence, journal_generation, journal_digest from ordinary_grade_imports
			where admission_id = $1 and run_id = $2 and job_id = $3 and producer_attempt = $4 and push = $5`,
			admissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push).Scan(
			&stored.JournalSequence, &stored.JournalGeneration, &stored.JournalDigest); err != nil {
			return err
		}
		if stored.JournalSequence != receipt.JournalSequence || stored.JournalGeneration != receipt.JournalGeneration ||
			stored.JournalDigest != receipt.JournalDigest {
			return ordinarygrade.ErrGradeImportConflict
		}
		return nil
	})
}

// ReadOrdinaryGradePendingProducers reads, for each listed admission, the newest producer that the
// broker's observations verified for it, by completion time, then run and job ID, and returns them
// by admission ID. An admission has no entry when it has no recorded producer, when its newest one
// already has an import receipt, or when no admission has that ID. One query reads every
// admission, through the index on (admission_id, completed_at desc, run_id desc, job_id desc).
func (s *Store) ReadOrdinaryGradePendingProducers(ctx context.Context, admissionIDs []string) (map[string]ordinarygrade.PendingGrade, error) {
	pending := make(map[string]ordinarygrade.PendingGrade, len(admissionIDs))
	if len(admissionIDs) == 0 {
		return pending, nil
	}
	rows, err := s.Pool.Query(ctx, `select a.admission_id, newest.run_id, newest.job_id, newest.producer_attempt,
			newest.push, newest.completed_at
		from unnest($1::text[]) as a (admission_id)
		cross join lateral (
			select run_id, job_id, producer_attempt, push, completed_at from ordinary_grade_producers
			where admission_id = a.admission_id order by completed_at desc, run_id desc, job_id desc limit 1
		) newest
		where not exists (select from ordinary_grade_imports imported where imported.admission_id = a.admission_id
			and imported.run_id = newest.run_id and imported.job_id = newest.job_id
			and imported.producer_attempt = newest.producer_attempt and imported.push = newest.push)`, admissionIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var admissionID string
		var grade ordinarygrade.PendingGrade
		if err := rows.Scan(&admissionID, &grade.RunID, &grade.JobID, &grade.ProducerAttempt, &grade.Push, &grade.CompletedAt); err != nil {
			return nil, err
		}
		grade.CompletedAt = grade.CompletedAt.UTC()
		pending[admissionID] = grade
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pending, nil
}
