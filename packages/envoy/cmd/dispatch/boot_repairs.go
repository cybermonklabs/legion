package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/poolguard"
)

const bootRepairRetry = time.Minute

const bootRepairRetryMaxMultiplier = 64

const bootRepairPassTimeout = 30 * time.Second

type bootRepairDeps struct {
	api.Deps
	documents            *docs.Service
	people               *peoplestore.PgPeopleStore
	canRevoke            bool
	issueLeases          duty.Leases
	retry                time.Duration
	repairParentStatuses bool
}

type bootRepairJob struct {
	name     string
	periodic bool
	skip     func(*bootRepairDeps) bool
	run      func(context.Context, bootRepairPass, *bootRepairDeps) bootRepairOutcome
}

type bootRepairPass struct {
	now      func() time.Time
	deadline time.Time
}

type bootRepairOutcome struct{ finished, progressed bool }

var bootRepairJobs = [...]bootRepairJob{
	{name: "parent-status-repair-once-ready", skip: func(deps *bootRepairDeps) bool {
		return !deps.repairParentStatuses || !deps.ParentStatusRule.On()
	}, run: func(ctx context.Context, _ bootRepairPass, deps *bootRepairDeps) bootRepairOutcome {
		err := api.RunParentStatusRepairAtBoot(poolguard.WithTransactionTracking(ctx), deps.Deps)
		if err != nil && ctx.Err() != context.Canceled {
			slog.Error("dispatch: run the parent status repair once the readiness gate opened", "error", err)
		}
		return bootRepairOutcome{finished: err == nil}
	}},
	{name: "retire-plain-refresh-tokens", run: func(ctx context.Context, _ bootRepairPass, deps *bootRepairDeps) bootRepairOutcome {
		failed, err := retirePlainRefreshTokens(ctx, deps.people, deps.IdentityCache)
		return bootRepairOutcome{finished: err == nil && (failed == 0 || !deps.canRevoke)}
	}},
	{name: "restore-decided-wordings", run: func(ctx context.Context, _ bootRepairPass, deps *bootRepairDeps) bootRepairOutcome {
		restored, copies, err := deps.documents.RestoreDecidedWordings(ctx)
		return bootRepairOutcome{finished: logBootRepair(ctx, "dispatch: restore decided asks' wordings", "dispatch: restored decided asks' wordings",
			err, "restored", restored, "copies", copies)}
	}},
	{name: "fill-review-content-hashes", run: func(ctx context.Context, _ bootRepairPass, deps *bootRepairDeps) bootRepairOutcome {
		result, err := docs.FillReviewContentHashes(ctx, deps.Store.Pool)
		return bootRepairOutcome{finished: logBootRepair(ctx, "dispatch: fill reviews' content hashes", "dispatch: filled reviews' content hashes",
			err, "filled", result.Filled, "unhashable", result.Unhashable)}
	}},
	{name: "fill-task-run-starts", skip: func(*bootRepairDeps) bool { return true }, run: runTaskRunStartsFill},
	{name: api.IssueAskRepairLease, periodic: true, run: func(ctx context.Context, _ bootRepairPass, deps *bootRepairDeps) bootRepairOutcome {
		api.RunIssueAskRepair(ctx, deps.Deps, deps.issueLeases, deps.retry)
		return bootRepairOutcome{finished: true}
	}},
}

func startBootRepairs(ctx context.Context, workers *sync.WaitGroup, leases duty.Leases, deps *bootRepairDeps) {
	if deps.retry == 0 {
		deps.retry = bootRepairRetry
	}
	for _, job := range bootRepairJobs[:] {
		if job.periodic {
			workers.Go(func() { job.run(ctx, bootRepairPass{now: clock.Real().Now}, deps) })
		}
	}
	workers.Go(func() {
		runBootRepairs(ctx, clock.Real(), deps.retry, func(job bootRepairJob) bootRepairOutcome {
			if job.skip != nil && job.skip(deps) {
				return bootRepairOutcome{finished: true}
			}
			return tryBootRepair(ctx, leases, job, deps)
		})
	})
}

func runBootRepairs(ctx context.Context, clk clock.Clock, retry time.Duration, try func(bootRepairJob) bootRepairOutcome) {
	var finished [len(bootRepairJobs)]bool
	backoff := duty.Backoff{First: retry, Max: bootRepairRetryMaxMultiplier * retry}
	for ctx.Err() == nil {
		allDone, resumed := true, false
		for i, job := range bootRepairJobs[:] {
			if job.periodic || finished[i] || ctx.Err() != nil {
				continue
			}
			outcome := try(job)
			finished[i] = outcome.finished
			allDone = allDone && outcome.finished
			resumed = resumed || !outcome.finished && outcome.progressed
		}
		if resumed {
			backoff.Reset()
		}
		if allDone || clk.Sleep(ctx, duty.Jittered(backoff.Next())) != nil {
			return
		}
	}
}

func tryBootRepair(ctx context.Context, leases duty.Leases, job bootRepairJob, deps *bootRepairDeps) bootRepairOutcome {
	var outcome bootRepairOutcome
	duty.Exclusive(ctx, nil, leases, job.name, time.Time{}, 0, func(ctx context.Context) {
		outcome = runBootRepairPass(ctx, clock.Real(), job, deps)
	})
	return outcome
}

func runBootRepairPass(ctx context.Context, clk bootClock, job bootRepairJob, deps *bootRepairDeps) bootRepairOutcome {
	deadline := clk.Now().Add(bootRepairPassTimeout)
	passCtx, cancel := clk.WithTimeout(ctx, bootRepairPassTimeout)
	defer cancel()
	return job.run(passCtx, bootRepairPass{now: clk.Now, deadline: deadline}, deps)
}

func runTaskRunStartsFill(ctx context.Context, pass bootRepairPass, deps *bootRepairDeps) bootRepairOutcome {
	fill, err := store.FillTaskRunStartsBatches(poolguard.WithTransactionTracking(ctx), deps.Store.Pool, pass.now, pass.deadline)
	counts := []any{"batches", fill.Batches, "plans", fill.Plans, "filled", fill.Filled, "unreadable", fill.Unreadable}
	outcome := bootRepairOutcome{progressed: fill.Batches > 0}
	if err == nil && !fill.Ended || err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		slog.Info("dispatch: the task run starts fill stopped for this pass; the next pass goes on from its stored position", counts...)
		return outcome
	}
	outcome.finished = logBootRepair(ctx, "dispatch: fill task run starts for stored document versions",
		"dispatch: no stored document version owes its task run starts", err, counts...)
	return outcome
}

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

func retirePlainRefreshTokens(ctx context.Context, people *peoplestore.PgPeopleStore, cache *identity.Cache) (int, error) {
	retired, failed, err := people.RetirePlainRefreshTokens(ctx, cache.ForgetLogin)
	logBootRepair(ctx, "dispatch: retire the refresh tokens stored in plain text", "dispatch: retired the refresh tokens stored in plain text",
		err, "retired", retired, "failed", failed)
	return failed, err
}
