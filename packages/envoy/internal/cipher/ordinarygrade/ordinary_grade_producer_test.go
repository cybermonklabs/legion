package ordinarygrade

import "testing"

// Producer is the completed merge job of the selected completed run whose revision carries the
// admitted caller, and nothing before the observation verified that job.
func TestForwardProducerIsTheVerifiedMergeJob(t *testing.T) {
	r := newForwardRig(t, nil)
	if grade, ok := r.forward.Producer(r.envelope); ok {
		t.Fatalf("producer of a fresh observation = %+v", grade)
	}
	r.currentRun()
	if grade, ok := r.forward.Producer(r.envelope); ok {
		t.Fatalf("producer before the run's jobs = %+v", grade)
	}
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	grade, ok := r.forward.Producer(r.envelope)
	if !ok || grade.RunID != 90 || grade.JobID != 71 || grade.ProducerAttempt != 2 || grade.Push != fixtureHead ||
		!grade.CompletedAt.Equal(fixtureAttemptStart(2).Add(1e9)) {
		t.Fatalf("producer = %+v, %t; want merge job 71 of attempt 2 of run 90", grade, ok)
	}
}

// A publication-only retry keeps its grade: the producer is the origin attempt's merge job 201
// of run 90, never the retry's copy of it (job 205), once the retry's origin is bound.
func TestForwardProducerOfAPublicationOnlyRetry(t *testing.T) {
	r := newTerminalPublicationRetry(t, "failure")
	r.recordPreviousPublisherAttempt()
	r.bindRetryOrigin()
	grade, ok := r.forward.Producer(r.envelope)
	if !ok || grade.RunID != 90 || grade.Push != fixtureHead || grade.JobID != 201 || grade.ProducerAttempt != 1 {
		t.Fatalf("producer of a publication-only retry = %+v, %t; want merge job 201 of attempt 1, which produced the original grade", grade, ok)
	}
}
