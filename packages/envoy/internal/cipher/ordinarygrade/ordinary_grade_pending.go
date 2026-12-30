package ordinarygrade

import (
	"regexp"
	"time"
)

var ordinaryGradeReceiptDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// PendingGrade is the protected source's most recent eligible producer on the exact
// admitted ref. It supplies scheduling data and never authorizes source reads.
type PendingGrade struct {
	// The numeric GitHub Actions workflow run ID.
	RunID int64 `json:"run_id"`
	// The numeric GitHub Actions job ID of the grading producer.
	JobID int64 `json:"job_id"`
	// The workflow attempt that ran the grading producer.
	ProducerAttempt int64 `json:"producer_attempt"`
	// The commit on the admitted ref that the job graded.
	Push string `json:"push"`
	// The verified UTC completion time of the job.
	CompletedAt time.Time `json:"completed_at"`
}

// ValidAt checks the admitted observation interval and the producer coordinates.
func (p PendingGrade) ValidAt(installedAt, cutoff time.Time) bool {
	return p.RunID > 0 && p.JobID > 0 && p.JobID < 1<<62 && p.ProducerAttempt > 0 &&
		forwardCommit(p.Push) && p.Push != forwardZero && forwardTime(p.CompletedAt) &&
		!p.CompletedAt.Before(installedAt) && !p.CompletedAt.After(cutoff)
}

// SameJob reports whether both summaries identify the same immutable producer.
func (p PendingGrade) SameJob(other PendingGrade) bool {
	return p.RunID == other.RunID && p.JobID == other.JobID && p.ProducerAttempt == other.ProducerAttempt && p.Push == other.Push
}

// GradeImportReceipt is the scheduled writer's acknowledgment after durable journal
// publication and tracker publication for the same producer.
type GradeImportReceipt struct {
	// The pending producer identified by the observation.
	PendingGrade PendingGrade `json:"pending_grade"`
	// The sequence number of the durable journal observation.
	JournalSequence int64 `json:"journal_sequence"`
	// The object generation of the durable journal observation.
	JournalGeneration int64 `json:"journal_generation"`
	// The SHA-256 digest of the durable journal observation.
	JournalDigest string `json:"journal_digest"`
}

// ValidJournalReference checks the acknowledgment's authority record coordinates.
func (r GradeImportReceipt) ValidJournalReference() bool {
	return r.JournalSequence > 0 && r.JournalGeneration > 0 && ordinaryGradeReceiptDigest.MatchString(r.JournalDigest)
}
