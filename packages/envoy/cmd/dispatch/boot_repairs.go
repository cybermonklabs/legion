package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/poolguard"
)

const bootRepairRetry = time.Minute

const bootRepairRetryMaxMultiplier = 64

const bootRepairPassTimeout = 30 * time.Second

const (
	deliverySeedPause     = 10 * time.Millisecond
	deliverySeedBusyPause = 250 * time.Millisecond
	deliverySeedBusyTries = 40
)

type bootRepairDeps struct {
	core.Deps
	people               *peoplestore.PgPeopleStore
	canRevoke            bool
	issueLeases          duty.Leases
	retry                time.Duration
	leaseInterval        time.Duration
	repairParentStatuses bool
	taskRunStarts        store.TaskRunStartsFiller
}

type bootRepairJob struct {
	name     string
	periodic bool
	skip     func(*bootRepairDeps) bool
	run      func(context.Context, *bootRepairDeps) bootRepairOutcome
}

type bootRepairOutcome struct{ finished, progressed bool }

var bootRepairJobs = [...]bootRepairJob{
	{name: "parent-status-repair-once-ready", skip: func(deps *bootRepairDeps) bool {
		return !deps.repairParentStatuses || !deps.ParentStatusRule.On()
	}, run: func(ctx context.Context, deps *bootRepairDeps) bootRepairOutcome {
		err := usecases.RunParentStatusRepairAtBoot(poolguard.WithTransactionTracking(ctx), deps.Deps)
		if err != nil && ctx.Err() != context.Canceled {
			slog.Error("dispatch: run the parent status repair once the readiness gate opened", "error", err)
		}
		return bootRepairOutcome{finished: err == nil}
	}},
	{name: "retire-plain-refresh-tokens", run: func(ctx context.Context, deps *bootRepairDeps) bootRepairOutcome {
		failed, err := retirePlainRefreshTokens(ctx, deps.people, deps.IdentityCache)
		return bootRepairOutcome{finished: err == nil && (failed == 0 || !deps.canRevoke)}
	}},
	{name: "fill-review-content-hashes", run: func(ctx context.Context, deps *bootRepairDeps) bootRepairOutcome {
		result, err := docs.FillReviewContentHashes(ctx, deps.Store.Pool)
		return bootRepairOutcome{finished: logBootRepair(ctx, "dispatch: fill reviews' content hashes", "dispatch: filled reviews' content hashes",
			err, "filled", result.Filled, "unhashable", result.Unhashable)}
	}},
	{name: "fill-task-run-starts", run: runTaskRunStartsFill},
	{name: "seed-event-delivery-state", run: func(ctx context.Context, deps *bootRepairDeps) bootRepairOutcome {
		horizon := events.NewHorizon(deps.Store.Pool)
		return runDeliverySeed(ctx, clock.Real(), func(ctx context.Context) (bool, error) {
			return events.SeedDeliveryState(ctx, deps.Store, horizon, 500)
		})
	}},
	{name: usecases.IssueAskRepairLease, periodic: true, run: func(ctx context.Context, deps *bootRepairDeps) bootRepairOutcome {
		usecases.RunIssueAskRepair(ctx, deps.Deps, deps.issueLeases, deps.retry, deps.leaseInterval)
		return bootRepairOutcome{finished: true}
	}},
}

func runDeliverySeed(ctx context.Context, clk clock.Clock, page func(context.Context) (bool, error)) bootRepairOutcome {
	var outcome bootRepairOutcome
	var held int64
	tries := 0
	for ctx.Err() == nil {
		done, err := page(ctx)
		if err == nil {
			outcome.progressed = true
		}
		if done {
			outcome.finished = true
			return outcome
		}
		pause := deliverySeedPause
		if busy, ok := errors.AsType[*store.DeliverySeedBusyError](err); ok {
			if busy.EventID != held {
				// A page names the first held event past the cursor, so another one shows that the cursor passed the last.
				outcome.progressed = outcome.progressed || held != 0
				held, tries = busy.EventID, 0
			}
			if tries++; tries < deliverySeedBusyTries {
				err, pause = nil, deliverySeedBusyPause
			}
		}
		if err != nil {
			if ctx.Err() == nil {
				logBootRepair(ctx, "dispatch: seed event delivery state", "dispatch: seeded event delivery state", err)
			}
			return outcome
		}
		if clk.Sleep(ctx, pause) != nil {
			return outcome
		}
	}
	return outcome
}

func oneShotBootRepairLeases() []string {
	var leases []string
	for _, job := range bootRepairJobs {
		if !job.periodic {
			leases = append(leases, job.name)
		}
	}
	return leases
}

func runTaskRunStartsFill(ctx context.Context, deps *bootRepairDeps) bootRepairOutcome {
	deadline, _ := ctx.Deadline()
	fill, err := deps.taskRunStarts.Fill(poolguard.WithTransactionTracking(ctx), deps.Store.Pool, time.Now, deadline)
	counts := []any{"batches", fill.Batches, "filled", fill.Filled, "unreadable", fill.Unreadable}
	outcome := bootRepairOutcome{progressed: fill.Filled > 0 || fill.Unreadable > 0}
	if err == nil && !fill.Ended || err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		slog.Info("dispatch: the task run starts fill stopped for this pass; the next pass selects the versions still owed", counts...)
		return outcome
	}
	outcome.finished = logBootRepair(ctx, "dispatch: fill task run starts for stored document versions",
		"dispatch: no stored document version owes its task run starts", err, counts...)
	return outcome
}

func startBootRepairs(ctx context.Context, workers *sync.WaitGroup, runner *jobRunner, leases duty.Leases, deps *bootRepairDeps) {
	if deps.retry == 0 {
		deps.retry = bootRepairRetry
	}
	for _, job := range bootRepairJobs[:] {
		if job.periodic && runner.recordJob(jobIssueAskRepair) {
			workers.Go(func() { job.run(ctx, deps) })
		}
	}
	if !runner.recordJob(jobBootRepairs) {
		return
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
		allDone, progressed := true, false
		for i, job := range bootRepairJobs[:] {
			if job.periodic || finished[i] || ctx.Err() != nil {
				continue
			}
			outcome := try(job)
			finished[i] = outcome.finished
			allDone = allDone && outcome.finished
			progressed = progressed || outcome.progressed
		}
		if progressed {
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
	passCtx, cancel := clk.WithTimeout(ctx, bootRepairPassTimeout)
	defer cancel()
	return job.run(passCtx, deps)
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
