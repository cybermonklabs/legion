package ordinarygrade

import (
	"errors"
	"regexp"
	"time"
)

var ordinaryGradeReceiptDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// ErrGradeImportConflict means the producer already has a receipt with another journal reference.
var ErrGradeImportConflict = errors.New("import_conflict")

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

// Producer reads the grading producer that an observation envelope verified on its target
// activity: the completed merge job of the selected completed run, or, for a publication-only
// retry, the completed merge job of the origin attempt that the retry republished. The envelope
// need not be closed: the store records the producer from every checked successor that verifies
// one (FinishOrdinaryGradeObservation). The selected run is the target activity's highest-numbered
// run, chosen only once every run that discovery listed has its exact GET. The run's revision must
// carry the admitted caller blob. It returns false when the envelope does not verify such a job.
// The result is scheduling data and never authorizes a read.
func (f *Forward) Producer(envelope []byte) (PendingGrade, bool) {
	s, err := f.decodeEnvelope(envelope)
	if err != nil {
		return PendingGrade{}, false
	}
	run, ok := s.Runs[f.selectedRun(&s)]
	if !ok || run.ID <= 0 || run.Status != "completed" || f.scope.VerifiedCallerRevisions[run.Head] != f.scope.CallerBlob {
		return PendingGrade{}, false
	}
	roster := readForwardRoster(s.Jobs, run)
	job := roster.Merge
	if job == nil && roster.Publisher != nil && s.Origin != nil && s.Origin.ID == run.ID && s.Origin.Attempt < run.Attempt {
		job = readForwardRoster(s.OriginJobs, *s.Origin).Merge
	}
	if job == nil || job.Status != "completed" || job.conclusion() == "skipped" || job.RunID != run.ID {
		return PendingGrade{}, false
	}
	grade := PendingGrade{RunID: run.ID, JobID: job.ID, ProducerAttempt: job.Attempt, Push: run.Head,
		CompletedAt: readForwardTime(job.CompletedAt)}
	if !grade.ValidAt(f.scope.Boundary.At, f.scope.Cutoff) {
		return PendingGrade{}, false
	}
	return grade, true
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
