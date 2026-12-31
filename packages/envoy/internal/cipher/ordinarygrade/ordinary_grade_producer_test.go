package ordinarygrade

import (
	"encoding/json"
	"testing"
)

// Producer is the completed merge job of the selected completed run whose revision carries the
// admitted caller, and nothing before the observation verified that job.
func TestForwardProducerIsTheVerifiedMergeJob(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	r := newTerminalPublicationRetry(t, "failure")
	r.recordPreviousPublisherAttempt()
	r.bindRetryOrigin()
	grade, ok := r.forward.Producer(r.envelope)
	if !ok || grade.RunID != 90 || grade.Push != fixtureHead || grade.JobID != 201 || grade.ProducerAttempt != 1 {
		t.Fatalf("producer of a publication-only retry = %+v, %t; want merge job 201 of attempt 1, which produced the original grade", grade, ok)
	}
}

// Two merge jobs in one run make the producer ambiguous. The jobs page that holds both is unknown
// evidence: the broker records no producer and permits no producer log read. A complete roster
// that holds both fresh merge jobs names no merge job, never the last of the two.
func TestForwardRecordsNoProducerForTwoMergeJobs(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.rejectResponse(fixtureJobs, fixtureList("jobs", fixtureMergeFor(71, 2), fixtureMergeFor(74, 2)))
	if grade, ok := r.forward.Producer(r.envelope); ok {
		t.Fatalf("producer of a run with two merge jobs = %+v; want none", grade)
	}
	r.deny(fixtureProducer)
	jobs := forwardPageEvidence[forwardJob]{Pages: 1, Count: 2}
	for _, id := range []int{71, 74} {
		data, err := json.Marshal(fixtureMergeFor(id, 1))
		if err != nil {
			t.Fatal(err)
		}
		var job forwardJob
		if err := json.Unmarshal(data, &job); err != nil {
			t.Fatal(err)
		}
		jobs.Rows = append(jobs.Rows, job)
	}
	run := forwardRunEvidence{ID: 90, Attempt: 1, Head: fixtureHead, Status: "completed"}
	if merge := readForwardRoster(jobs, run).Merge; merge != nil {
		t.Fatalf("roster of two fresh merge jobs names merge job %d; want none", merge.ID)
	}
	jobs.Rows, jobs.Count = jobs.Rows[:1], 1
	if merge := readForwardRoster(jobs, run).Merge; merge == nil || merge.ID != 71 {
		t.Fatalf("roster of one fresh merge job names %+v; want job 71", merge)
	}
}
