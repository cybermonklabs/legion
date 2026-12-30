package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
)

// OrdinaryGradeImportAcknowledged reports whether this exact producer already left the queue.
func (s *Store) OrdinaryGradeImportAcknowledged(ctx context.Context, admissionID string, grade ordinarygrade.PendingGrade) (bool, error) {
	var known bool
	err := s.Pool.QueryRow(ctx, `select exists (select 1 from ordinary_grade_imports
		where admission_id = $1 and run_id = $2 and job_id = $3 and producer_attempt = $4 and push = $5)`,
		admissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push).Scan(&known)
	return known, err
}

// AcknowledgeOrdinaryGradeImport saves the authenticated writer's receipt for the exact
// pending producer bound at ticket creation. Ticket expiration ends forwarding only.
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
		_, err = tx.Exec(ctx, `insert into ordinary_grade_imports
			(admission_id, run_id, job_id, producer_attempt, push, journal_sequence, journal_generation, journal_digest)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
			on conflict (admission_id, run_id, job_id, producer_attempt, push) do nothing`,
			admissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push,
			receipt.JournalSequence, receipt.JournalGeneration, receipt.JournalDigest)
		return err
	})
}
