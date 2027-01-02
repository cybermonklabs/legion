package delivery

import (
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
)

// A replay of a workflow delivery reads the run and its jobs, as main's does, when the delivery
// names an attempt the stored proof is not of, or when the stored listing was short. Like main's
// repeat, it writes the jobs only where its own jobs receipt does not stand: a short listing
// claims none, so the replay of that delivery writes the listing GitHub answers then. The listing
// names attempt 2's job while the run endpoint answers attempt 1, so it proves no attempt.
func TestAReplayedWorkflowDeliveryReadsJobsWhenTheAttemptIsNewerOrUnproved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		eventAttempt int
		shortListing bool
	}{
		{name: "delivery names attempt 2", eventAttempt: 2},
		{name: "stored jobs listing was short", eventAttempt: 1, shortListing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			const id = 996
			failed, passed := rerunFailedProduction(), rerunPassedProduction()
			failed["run_attempt"], passed["run_attempt"] = 1, 2
			fake := newRerunRun(t, id, DeliveryRunKindDeploy, failed)
			fake.ended.Store(true)
			if tc.shortListing {
				fake.listing.Store(new(map[string]any{"total_count": 2, "jobs": []map[string]any{failed}}))
			}
			err := fake.deliver(ctx, pool, settings, "replayed-in-progress", "in_progress", tc.eventAttempt)
			if tc.shortListing && !errors.Is(err, errRunJobsNotAllEnded) || !tc.shortListing && err != nil {
				t.Fatalf("handle the original in-progress delivery: %v; want an error only for the short listing, that not all jobs ended", err)
			}
			wantStored := "attempt 1, completed true, final jobs true"
			if tc.shortListing {
				wantStored = "attempt 1, completed true, final jobs false"
			}
			if stored, got := rerunStored(t, ctx, pool, id), jobReplayRow(t, ctx, pool, id, jobReplayProduction); stored != wantStored || got != describeRerunFailed() {
				t.Fatalf("control: run %d = %s and production job [%s], want %s and failure [%s]",
					id, stored, got, wantStored, describeRerunFailed())
			}

			fake.list(passed)
			reads, listings := fake.runReads.Load(), fake.listings.Load()
			if err := fake.deliver(ctx, pool, settings, "replayed-in-progress", "in_progress", tc.eventAttempt); err != nil {
				t.Fatalf("replay while the run endpoint still answers attempt 1: %v", err)
			}
			wantJob, wantFinal := describeRerunFailed(), true
			if tc.shortListing {
				wantJob, wantFinal = describeRerunPassed(), false
			}
			got, read, listed := jobReplayRow(t, ctx, pool, id, jobReplayProduction), fake.runReads.Load()-reads, fake.listings.Load()-listings
			if got != wantJob || read != 1 || listed != 1 {
				t.Fatalf("replay read the run %d times, listed jobs %d times and left the production job [%s], want one read, one listing and the job [%s]",
					read, listed, got, wantJob)
			}
			if stored := rerunStored(t, ctx, pool, id); stored != "attempt 1, completed true, final jobs true" {
				t.Errorf("the replay left %s, want main's final-listing stamp", stored)
			}
			if proof, err := storedRunJobs(ctx, pool, deliveryRepo, id); err != nil || proof.attempt != 1 || proof.final != wantFinal {
				t.Errorf("the replay left workflow proof %+v, %v, want attempt 1 with final proof %t: the listing of attempt 2's job proves none",
					proof, err, wantFinal)
			}
		})
	}
}

func TestChecksRepairStillSkipsItsMismatchedListingButWorkflowReplayReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id, guid = 997, "checks-before-mismatched-repair"
	failed, passed := rerunFailedProduction(), rerunPassedProduction()
	failed["run_attempt"], passed["run_attempt"] = 1, 2
	fake := newRerunRun(t, id, DeliveryRunKindPRChecks, passed)
	var runListings atomic.Int32
	fake.handle(prChecksRunsRoute, func(w http.ResponseWriter, _ *http.Request) {
		runListings.Add(1)
		mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": []any{fake.answer()}})
	})
	deliver := func() {
		t.Helper()
		if err := fake.deliver(ctx, pool, settings, guid, "in_progress", 1); err != nil {
			t.Fatalf("deliver attempt 1 of run %d: %v", id, err)
		}
	}
	deliver()
	if effects := appliedEffects(t, ctx, pool, guid); effects[effectRun] != 1 || fake.runReads.Load() != 1 || fake.listings.Load() != 0 {
		t.Fatalf("control: unfinished delivery wrote receipts %v and made %d run reads and %d jobs listings, want its run receipt and one run read",
			effects, fake.runReads.Load(), fake.listings.Load())
	}

	fake.ended.Store(true)
	r := NewReconcile(pool, fake.client, events.NewBroker(), NewAttributor())
	r.runOnce(ctx)
	if got := jobReplayRow(t, ctx, pool, id, jobReplayProduction); fake.listings.Load() != 1 || got != describeRerunPassed() || !completedWithConclusion(t, ctx, pool, id) {
		t.Fatalf("control: checks repair made %d jobs listings and stored job [%s], want completed run 1 and one listing storing the attempt-2 job [%s]",
			fake.listings.Load(), got, describeRerunPassed())
	}
	beforeRuns := runListings.Load()
	r.runOnce(ctx)
	if runListings.Load() <= beforeRuns || fake.listings.Load() != 1 {
		t.Fatalf("second checks repair made %d workflow listings and %d additional jobs listings, want to see the same run and skip its jobs as main does",
			runListings.Load()-beforeRuns, fake.listings.Load()-1)
	}
	if proof, err := storedRunJobs(ctx, pool, deliveryRepo, id); err != nil || proof.attempt != 1 || proof.final {
		t.Errorf("the mismatched repair left workflow proof %+v, %v, want attempt 1 without final proof from attempt 2", proof, err)
	}

	jobs, err := ListRunJobs(ctx, pool, deliveryRepo, id)
	if err != nil {
		t.Fatalf("list the jobs before the ordinary write: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, id, new(1), jobs, ListedWhileRunning()); err != nil {
		t.Fatalf("rewrite the same jobs without terminal proof: %v", err)
	}
	fake.list(failed)
	reads, listings := fake.runReads.Load(), fake.listings.Load()
	deliver()
	if got := jobReplayRow(t, ctx, pool, id, jobReplayProduction); fake.runReads.Load()-reads != 1 || fake.listings.Load()-listings != 1 || got != describeRerunFailed() {
		t.Fatalf("workflow replay made %d run reads and %d listings and stored job [%s], want one of each and the failed attempt-1 job [%s]",
			fake.runReads.Load()-reads, fake.listings.Load()-listings, got, describeRerunFailed())
	}
	reads, listings = fake.runReads.Load(), fake.listings.Load()
	deliver()
	if fake.runReads.Load() != reads || fake.listings.Load() != listings {
		t.Fatalf("workflow replay with corrected terminal proof made %d run reads and %d listings, want none",
			fake.runReads.Load()-reads, fake.listings.Load()-listings)
	}
}

func TestAReplayedWorkflowDeliveryWithNoNamedAttemptReadsAsMain(t *testing.T) {
	t.Parallel()
	for _, attempt := range []string{"", "0"} {
		t.Run(fmt.Sprintf("attempt %q", attempt), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			const id, guid = 998, "workflow-without-a-named-attempt"
			fake := newRerunRun(t, id, DeliveryRunKindDeploy, rerunFailedProduction())
			fake.attempt.Store(0)
			fake.ended.Store(true)
			payload := map[string]string{"kind": "workflow", "action": "in_progress", "run_id": fmt.Sprint(id)}
			if attempt != "" {
				payload["run_attempt"] = attempt
			}
			deliver := func() {
				t.Helper()
				if _, err := storeWorkflowDelivery(withDeliveryID(ctx, guid), fakeIntakeClock(), pool, fake.client, settings, DeliveryRunKindDeploy, payload); err != nil {
					t.Fatalf("deliver run %d with attempt %q: %v", id, attempt, err)
				}
			}
			deliver()
			if effects := appliedEffects(t, ctx, pool, guid); effects[effectRun] != 1 || effects[effectRunJobs] != 1 ||
				fake.runReads.Load() != 1 || fake.listings.Load() != 1 {
				t.Fatalf("control: first delivery wrote receipts %v and read the run %d times and its jobs %d times, want one receipt and one read of each",
					effects, fake.runReads.Load(), fake.listings.Load())
			}
			if got := rerunStored(t, ctx, pool, id); got != "attempt 0, completed true, final jobs true" {
				t.Fatalf("control: first delivery left %s, want the completed run with unnamed attempt and terminal jobs", got)
			}
			deliver()
			if fake.runReads.Load() != 2 || fake.listings.Load() != 2 {
				t.Fatalf("original and replay each should read the run and jobs once, got %d run reads and %d jobs listings", fake.runReads.Load(), fake.listings.Load())
			}
		})
	}
}

// Attempt 1 of a deploy run completed, and GitHub's whole listing of its jobs, made after the
// attempt ended, names no attempt for the job: GitHub sent no run_attempt, which its job schema
// does not require. Main reads the run and lists its jobs on every workflow delivery, so a replay
// of the completed delivery reads each once more. In the control, the listing's job names attempt
// 1, and the replay reads nothing.
//
// A release that takes a listing whose jobs name no attempt as proof of the attempt's jobs fails
// the first case: the replay reads nothing, though no job showed that the listing is of attempt 1
// and not of a re-run that began between the read of the run and the listing.
func TestAReplayedWorkflowDeliveryWhoseJobsNameNoAttemptReadsAsMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		jobAttempt int
		wantReads  int32
	}{
		{name: "the job names no attempt", wantReads: 1},
		{name: "control: the job names attempt 1", jobAttempt: 1, wantReads: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			const id, guid = 1000, "workflow-whose-jobs-name-no-attempt"
			job := rerunFailedProduction()
			delete(job, "run_attempt")
			if tc.jobAttempt != 0 {
				job["run_attempt"] = tc.jobAttempt
			}
			fake := newRerunRun(t, id, DeliveryRunKindDeploy, job)
			fake.ended.Store(true)
			deliver := func() {
				t.Helper()
				if err := fake.deliver(ctx, pool, settings, guid, "completed", 1); err != nil {
					t.Fatalf("deliver the end of attempt 1 of run %d: %v", id, err)
				}
			}
			deliver()
			if effects := appliedEffects(t, ctx, pool, guid); effects[effectRun] != 1 || effects[effectRunJobs] != 1 ||
				fake.runReads.Load() != 1 || fake.listings.Load() != 1 {
				t.Fatalf("control: first delivery wrote receipts %v and read the run %d times and its jobs %d times, want both receipts and one read of each",
					effects, fake.runReads.Load(), fake.listings.Load())
			}
			if stored, got := rerunStored(t, ctx, pool, id), jobReplayRow(t, ctx, pool, id, jobReplayProduction); stored != "attempt 1, completed true, final jobs true" || got != describeRerunFailed() {
				t.Fatalf("control: first delivery left run %d = %s and production job [%s], want attempt 1 completed with main's final-listing stamp and the failure [%s]",
					id, stored, got, describeRerunFailed())
			}
			deliver()
			if read, listed := fake.runReads.Load()-1, fake.listings.Load()-1; read != tc.wantReads || listed != tc.wantReads {
				t.Fatalf("the replay read the run %d times and listed its jobs %d times, want %d of each", read, listed, tc.wantReads)
			}
		})
	}
}

func TestAWorkflowReplayReadsAfterAnOlderWriterWritesTheSameJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id, guid = 999, "workflow-across-an-older-jobs-write"
	fake := newRerunRun(t, id, DeliveryRunKindPRChecks, rerunFailedProduction())
	fake.ended.Store(true)
	deliver := func(want int32) {
		t.Helper()
		reads, listings := fake.runReads.Load(), fake.listings.Load()
		if err := fake.deliver(ctx, pool, settings, guid, "completed", 1); err != nil {
			t.Fatalf("deliver run %d: %v", id, err)
		}
		if fake.runReads.Load()-reads != want || fake.listings.Load()-listings != want {
			t.Fatalf("delivery made %d run reads and %d jobs listings, want %d of each",
				fake.runReads.Load()-reads, fake.listings.Load()-listings, want)
		}
	}
	deliver(1)
	deliver(0)

	// An older build's job intake lists the run's jobs and writes them as a listing made while the
	// run runs, with the stored attempt.
	before := fake.listings.Load()
	fetched, _, err := ListWorkflowRunJobs(ctx, fakeIntakeClock(), fake.client, "acme", "widgets", id)
	if err != nil {
		t.Fatalf("list the jobs of run %d as the older writer does: %v", id, err)
	}
	attempt := 1
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, id, &attempt, RunJobs(deliveryRepo, id, fetched, settings.Production()),
		JobsListing{attempt: &attempt}.withJobAttempts(fetched)); err != nil {
		t.Fatalf("write the jobs of run %d as the older writer does: %v", id, err)
	}
	if fake.listings.Load()-before != 1 {
		t.Fatalf("control: the older writer listed the jobs %d times, want once", fake.listings.Load()-before)
	}
	deliver(0)

	if _, err := pool.Exec(ctx, `update delivery_runs
		set jobs_unfetchable_at = null, jobs_unfetchable_reason = null,
			jobs_complete = jobs_complete or true, jobs_complete_attempt = run_attempt
		where repo = $1 and run_id = $2`, deliveryRepo, id); err != nil {
		t.Fatalf("rewrite the listing bookkeeping as the older writer does: %v", err)
	}
	if got := rerunStored(t, ctx, pool, id); got != "attempt 1, completed true, final jobs true" {
		t.Fatalf("control: the older write left %s, want main's unchanged final-listing stamp", got)
	}
	deliver(1)
	deliver(0)
}
