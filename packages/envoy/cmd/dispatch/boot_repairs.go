package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/poolguard"
)

// bootRepairRetry is the issue-ask repair's wait between startup attempts and the first wait
// between rounds of the unfinished one-shot repairs.
const bootRepairRetry = time.Minute

// bootRepairRetryMaxMultiplier caps the base wait between one-shot repair rounds, before jitter.
const bootRepairRetryMaxMultiplier = 64

// bootRepairPassTimeout bounds each one-shot attempt so a blocked repair gives back its lease
// and the other repairs get a turn. Committed units survive a timeout.
const bootRepairPassTimeout = 30 * time.Second

type bootRepairDeps struct {
	api.Deps
	documents   *docs.Service
	people      *peoplestore.PgPeopleStore
	canRevoke   bool
	issueLeases duty.Leases
	retry       time.Duration
	// leaseInterval replaces the issue ask repair's interval where a test sets it
	// (DISPATCH_TEST_LEASE_INTERVAL); zero keeps api.IssueAskRepairInterval.
	leaseInterval time.Duration
	// repairParentStatuses is whether the parent status repair runs here: in a step-on process,
	// whose boot runs no release pass. A step-off boot runs it before it serves
	// (parentStatusReleasePass).
	repairParentStatuses bool
}

type bootRepairJob struct {
	name     string
	periodic bool
	// skip, where set, reports before the job's lease is taken that this process has nothing for
	// the job to do, which then counts as finished.
	skip func(*bootRepairDeps) bool
	// run reports whether the job needs no more attempts on this process.
	run func(context.Context, *bootRepairDeps) bool
}

var bootRepairJobs = [...]bootRepairJob{
	// The parent status repair (api.RunParentStatusRepairAtBoot), once a step-on process's gate
	// has opened: migrate's run repaired what stood before the rollout, and until the last process
	// of the earlier DISPATCH_PARENT_STATUS_RULE_PROJECTS stops it can close a newly listed issue
	// over an open one, which the next start or migrate run repairs. A reopen's comment stores
	// display trees, whose write can make a missing text_trees partition: DDL that this job runs only
	// after the gate, since the boot repairs start there.
	// It gates no readiness: the release pass of the same repair does.
	{name: "parent-status-repair-once-ready", skip: func(deps *bootRepairDeps) bool {
		return !deps.repairParentStatuses || !deps.ParentStatusRule.On()
	}, run: func(ctx context.Context, deps *bootRepairDeps) bool {
		err := api.RunParentStatusRepairAtBoot(poolguard.WithTransactionTracking(ctx), deps.Deps)
		if err != nil && ctx.Err() != context.Canceled {
			slog.Error("dispatch: run the parent status repair once the readiness gate opened", "error", err)
		}
		return err == nil
	}},
	{name: "retire-plain-refresh-tokens", run: func(ctx context.Context, deps *bootRepairDeps) bool {
		failed, err := retirePlainRefreshTokens(ctx, deps.people, deps.IdentityCache)
		return err == nil && (failed == 0 || !deps.canRevoke)
	}},
	{name: "restore-decided-wordings", run: func(ctx context.Context, deps *bootRepairDeps) bool {
		restored, copies, err := deps.documents.RestoreDecidedWordings(ctx)
		return logBootRepair(ctx, "dispatch: restore decided asks' wordings", "dispatch: restored decided asks' wordings",
			err, "restored", restored, "copies", copies)
	}},
	{name: "fill-review-content-hashes", run: func(ctx context.Context, deps *bootRepairDeps) bool {
		result, err := docs.FillReviewContentHashes(ctx, deps.Store.Pool)
		return logBootRepair(ctx, "dispatch: fill reviews' content hashes", "dispatch: filled reviews' content hashes",
			err, "filled", result.Filled, "unhashable", result.Unhashable)
	}},
	{name: api.IssueAskRepairLease, periodic: true, run: func(ctx context.Context, deps *bootRepairDeps) bool {
		api.RunIssueAskRepair(ctx, deps.Deps, deps.issueLeases, deps.retry, deps.leaseInterval)
		return true
	}},
}

// oneShotBootRepairLeases names the leases of the one-shot repairs, each its job's name
// (tryBootRepair), which jobBootRepairs declares.
func oneShotBootRepairLeases() []string {
	var leases []string
	for _, job := range bootRepairJobs {
		if !job.periodic {
			leases = append(leases, job.name)
		}
	}
	return leases
}

// startBootRepairs starts the recurring issue repair under its own lease caller
// (jobIssueAskRepair) and all the one-shot repairs on a single goroutine under the other caller
// (jobBootRepairs), each where runner's roles run it. serve calls it once the registry of live
// servers has admitted this process, and a step-on process only after its readiness gate has
// opened.
func startBootRepairs(ctx context.Context, workers *sync.WaitGroup, runner *jobRunner, leases duty.Leases, deps *bootRepairDeps) {
	if deps.retry == 0 {
		deps.retry = bootRepairRetry
	}
	for _, job := range bootRepairJobs[:] {
		if job.periodic && runner.recordJob(jobIssueAskRepair) {
			// Timer that stays.
			workers.Go(func() { job.run(ctx, deps) })
		}
	}
	if !runner.recordJob(jobBootRepairs) {
		return
	}
	// Boot pass with retries.
	workers.Go(func() {
		runBootRepairs(ctx, clock.Real(), deps.retry, func(job bootRepairJob) bool {
			if job.skip != nil && job.skip(deps) {
				return true
			}
			return tryBootRepair(ctx, leases, job, deps)
		})
	})
}

// runBootRepairs gives each unfinished one-shot an attempt in order, then retries only the
// unfinished jobs. A skipped lease or failed pass cannot keep the other jobs from running.
func runBootRepairs(ctx context.Context, clk clock.Clock, retry time.Duration, try func(bootRepairJob) bool) {
	var finished [len(bootRepairJobs)]bool
	backoff := duty.Backoff{First: retry, Max: bootRepairRetryMaxMultiplier * retry}
	for ctx.Err() == nil {
		allDone := true
		for i, job := range bootRepairJobs[:] {
			if job.periodic || finished[i] || ctx.Err() != nil {
				continue
			}
			finished[i] = try(job)
			allDone = allDone && finished[i]
		}
		if allDone || clk.Sleep(ctx, duty.Jittered(backoff.Next())) != nil {
			return
		}
	}
}

// tryBootRepair holds the lease while the pass owns and finishes its own database transactions.
func tryBootRepair(ctx context.Context, leases duty.Leases, job bootRepairJob, deps *bootRepairDeps) bool {
	var done bool
	duty.Exclusive(ctx, nil, leases, job.name, time.Time{}, 0, func(ctx context.Context) {
		done = runBootRepairPass(ctx, clock.Real(), job, deps)
	})
	return done
}

func runBootRepairPass(ctx context.Context, clk bootClock, job bootRepairJob, deps *bootRepairDeps) bool {
	passCtx, cancel := clk.WithTimeout(ctx, bootRepairPassTimeout)
	defer cancel()
	return job.run(passCtx, deps)
}

// logBootRepair preserves ordinary diagnostics, but logs document refusals as safe groups
// that retain joined operational causes without the document text.
func logBootRepair(ctx context.Context, failed, done string, err error, counts ...any) bool {
	if err != nil {
		if ctx.Err() != context.Canceled {
			logged := slog.AnyValue(err)
			if docs.RefusalClass(err) != "" {
				logged = docs.LoggedFault(err)
			}
			slog.Error(failed, append(counts, "error", logged)...)
		}
		return false
	}
	slog.Info(done, counts...)
	return true
}

// retirePlainRefreshTokens runs the retirement in a process that serves, so each sign-in it ends
// leaves this process's identity cache (cache) as its write commits.
func retirePlainRefreshTokens(ctx context.Context, people *peoplestore.PgPeopleStore, cache *identity.Cache) (int, error) {
	retired, failed, err := people.RetirePlainRefreshTokens(ctx, cache.ForgetLogin)
	logBootRepair(ctx, "dispatch: retire the refresh tokens stored in plain text", "dispatch: retired the refresh tokens stored in plain text",
		err, "retired", retired, "failed", failed)
	return failed, err
}
