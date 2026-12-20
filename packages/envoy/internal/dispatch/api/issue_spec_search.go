package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueSearchOwedInterval is how often the owed issue search worker looks for due rows: a second,
// so a spec version reaches the keyword readers of its issue within about two seconds, a tick and
// the batch after it, as a write reaches search_items (searchItemsWorkerInterval).
const issueSearchOwedInterval = time.Second

// RunIssueSearchOwedWorker writes, every issueSearchOwedInterval and at once again while a batch
// leaves due rows behind, the issue search writes spec versions owe (store.WriteOwedIssueSearch),
// until ctx ends. It polls because the version's trigger writes its owed row and notifies nothing.
// It takes no lease: a batch holds its issues' owner locks and takes its owed rows without waiting,
// so two processes' workers write disjoint batches or wait for each other outside any transaction.
// A batch that met a held row is retried at the next tick and logged at DEBUG; any other failure
// at ERROR. Cancellation is not a failure.
func RunIssueSearchOwedWorker(ctx context.Context, database *store.Store) {
	tick := time.NewTicker(issueSearchOwedInterval)
	defer tick.Stop()
	for {
		for ctx.Err() == nil {
			_, more, err := database.WriteOwedIssueSearch(ctx)
			if err != nil && ctx.Err() == nil {
				if errors.Is(err, store.ErrIssueSpecSearchBusy) {
					slog.Debug("dispatch: an owed issue search batch met a held row; it waits for the next tick", "error", err)
				} else {
					slog.Error("dispatch: an owed issue search batch failed; its rows wait for the next tick", "error", err)
				}
			}
			if err != nil || !more {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// issueSpecSearchBusyRetry is how long the issue spec passes wait after a step that met a held
// row; issueSpecSearchWaitRetry after one that found a transaction older than the migration still
// open or the cutover held off, which a roll or an operator ends in minutes, not seconds.
const (
	issueSpecSearchBusyRetry = time.Second
	issueSpecSearchWaitRetry = time.Minute
)

// NarrowWideIssueSearchAtBoot narrows, before the server serves, each issue row stored with more
// lexemes than the single-row bound (store.WideIssueSearchBatches, then store.NarrowWideIssueSearch
// batch by batch, widest first), so no write this release makes of such a row enters its whole
// vector in issues_search, while processes of the release before still serve. A batch that met a
// held row runs again after issueSpecSearchBusyRetry. It takes no lease: a second process booting
// beside it waits for the same issues' owners outside its transactions and finds them narrowed. A
// boot that stops leaves what its batches committed, and the next boot reads the rest. It answers
// how many rows it narrowed.
func NarrowWideIssueSearchAtBoot(ctx context.Context, database *store.Store) (int, error) {
	batches, err := database.WideIssueSearchBatches(ctx)
	if err != nil {
		return 0, err
	}
	narrowed := 0
	for _, keys := range batches {
		for {
			n, err := database.NarrowWideIssueSearch(ctx, keys)
			if errors.Is(err, store.ErrIssueSpecSearchBusy) {
				if err := clock.Real().Sleep(ctx, duty.Jittered(issueSpecSearchBusyRetry)); err != nil {
					return narrowed, err
				}
				continue
			}
			if err != nil {
				return narrowed, err
			}
			narrowed += n
			break
		}
	}
	return narrowed, nil
}

// RunIssueSpecSearchPasses makes the issue spec table's passes, one step at a time
// (store.StepIssueSpecSearch: the fill, the cutover once no process of a build that reads
// issues.search alone is in the fleet, processes.EarlierIssueSpecSearch, and the narrowing), until
// the narrowing is done or ctx ends. It takes no lease: each step locks the state row without
// waiting, so the processes of a roll take turns, step by step. A failed step is logged and tried
// again after issueSpecSearchBusyRetry.
func RunIssueSpecSearchPasses(ctx context.Context, database *store.Store) {
	for ctx.Err() == nil {
		step, err := database.StepIssueSpecSearch(ctx, processes.EarlierIssueSpecSearch)
		var wait time.Duration
		switch {
		case err != nil:
			if ctx.Err() == nil && !errors.Is(err, store.ErrIssueSpecSearchBusy) {
				slog.Error("dispatch: a step of the issue spec passes failed; it is tried again", "error", err)
			}
			wait = issueSpecSearchBusyRetry
		case step.Done:
			return
		case step.Waiting:
			wait = issueSpecSearchWaitRetry
		case step.Cut:
			slog.Info("dispatch: the issue spec cutover is set; issue writes store the key and the title alone")
		case step.Skipped > 0 && step.Filled == 0 && step.Narrowed == 0:
			wait = issueSpecSearchBusyRetry
		}
		if wait > 0 && clock.Real().Sleep(ctx, duty.Jittered(wait)) != nil {
			return
		}
	}
}
