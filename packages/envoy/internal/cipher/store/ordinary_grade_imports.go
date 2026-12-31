package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
)

// AcknowledgeOrdinaryGradeImport saves the authenticated writer's receipt for the exact
// pending producer bound at ticket creation. Ticket expiration ends forwarding only. The same
// receipt again changes nothing. A receipt for the same producer with another journal sequence,
// generation or digest is refused with ordinarygrade.ErrGradeImportConflict and changes nothing.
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

// ReadOrdinaryGradePendingProducer reads the newest producer that the broker's observations
// verified for the admission, by completion time, then run and job ID. It answers nil when the
// admission has no recorded producer or when the newest one already has an import receipt.
func (s *Store) ReadOrdinaryGradePendingProducer(ctx context.Context, admissionID string) (*ordinarygrade.PendingGrade, error) {
	var grade ordinarygrade.PendingGrade
	err := s.Pool.QueryRow(ctx, `select newest.run_id, newest.job_id, newest.producer_attempt, newest.push, newest.completed_at
		from (select * from ordinary_grade_producers where admission_id = $1
			order by completed_at desc, run_id desc, job_id desc limit 1) newest
		where not exists (select from ordinary_grade_imports imported where imported.admission_id = newest.admission_id
			and imported.run_id = newest.run_id and imported.job_id = newest.job_id
			and imported.producer_attempt = newest.producer_attempt and imported.push = newest.push)`,
		admissionID).Scan(&grade.RunID, &grade.JobID, &grade.ProducerAttempt, &grade.Push, &grade.CompletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	grade.CompletedAt = grade.CompletedAt.UTC()
	return &grade, nil
}
