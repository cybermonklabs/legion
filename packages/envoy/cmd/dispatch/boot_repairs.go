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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	documents     *docs.Service
	people        *store.PgPeopleStore
	canRevoke     bool
	renamePairs   []store.RepoRename
	renameReadErr error
	issueLeases   duty.Leases
	retry         time.Duration
}

type bootRepairJob struct {
	name     string
	periodic bool
	// run reports whether the job needs no more attempts on this process.
	run func(context.Context, *bootRepairDeps) bool
}

var bootRepairJobs = [...]bootRepairJob{
	{name: "retire-plain-refresh-tokens", run: func(ctx context.Context, deps *bootRepairDeps) bool {
		failed, err := retirePlainRefreshTokens(ctx, deps.people)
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
	{name: "rename-repositories", run: func(ctx context.Context, deps *bootRepairDeps) bool {
		return renameRepositories(ctx, deps.Store.Pool, deps.renamePairs, deps.renameReadErr)
	}},
	{name: api.IssueAskRepairLease, periodic: true, run: func(ctx context.Context, deps *bootRepairDeps) bool {
		api.RunIssueAskRepair(ctx, deps.Deps, deps.issueLeases, deps.retry)
		return true
	}},
}

// startBootRepairs starts the recurring issue repair under its own lease caller and all the
// one-shot repairs on a single goroutine under the other caller.
func startBootRepairs(ctx context.Context, workers *sync.WaitGroup, leases duty.Leases, deps *bootRepairDeps) {
	if deps.retry == 0 {
		deps.retry = bootRepairRetry
	}
	for _, job := range bootRepairJobs[:] {
		if job.periodic {
			workers.Go(func() { job.run(ctx, deps) })
		}
	}
	workers.Go(func() {
		runBootRepairs(ctx, clock.Real(), deps.retry, func(job bootRepairJob) bool {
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

func retirePlainRefreshTokens(ctx context.Context, people *store.PgPeopleStore) (int, error) {
	retired, failed, err := people.RetirePlainRefreshTokens(ctx)
	logBootRepair(ctx, "dispatch: retire the refresh tokens stored in plain text", "dispatch: retired the refresh tokens stored in plain text",
		err, "retired", retired, "failed", failed)
	return failed, err
}

func renameRepositories(ctx context.Context, pool *store.Pool, pairs []store.RepoRename, readErr error) bool {
	const summary = "dispatch: rewrote renamed repositories' old names"
	pass := store.RewriteRenamedRepositories(ctx, pool, pairs)
	if readErr != nil {
		pass.Failures++
		pass.Left = store.RepoRenamesLeft{}
		// The process's rename pairs are a boot snapshot. A later boot is needed to replace a
		// failed snapshot; retrying the write here would only retry with the same empty pairs.
		logBootRepair(ctx, summary, summary, readErr, pass.LogArgs()...)
		return true
	}
	return logBootRepair(ctx, summary, summary, pass.Err(), pass.LogArgs()...)
}
