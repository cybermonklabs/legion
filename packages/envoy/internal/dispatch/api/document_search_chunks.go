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

// searchChunkBuildInterval is how often the search chunk build loop looks for an owed owner while
// none is due: a second, so a save reaches the keyword readers about a second after its commit plus
// its build's units, as a write reaches search_items (searchItemsWorkerInterval).
const searchChunkBuildInterval = time.Second

// RunSearchChunkBuilds makes, one unit at a time (store.BuildOwedSearchChunks), the build of each
// owner a write owes its search chunks, until ctx ends; while none is due it looks again every
// searchChunkBuildInterval. It takes no lease: a unit claims its owner without waiting for one
// another process claimed, so the processes of a roll build different owners. A unit that met a held
// row is logged at DEBUG, any other failure at ERROR; its owner is due again after its back-off.
// Cancellation is not a failure.
func RunSearchChunkBuilds(ctx context.Context, database *store.Store) {
	for ctx.Err() == nil {
		build, err := database.BuildOwedSearchChunks(ctx)
		if err != nil && ctx.Err() == nil {
			if errors.Is(err, store.ErrSearchChunksBusy) {
				slog.Debug("dispatch: a search chunk build met a held row; its owner is due again in a second", "error", err)
			} else {
				slog.Error("dispatch: a search chunk build failed; its owner is due again after its back-off", "error", err)
			}
		}
		if build.Claimed {
			continue
		}
		if clock.Real().Sleep(ctx, searchChunkBuildInterval) != nil {
			return
		}
	}
}

// RunDocumentSearchChunkPasses makes the document search passes, one step at a time
// (store.StepDocumentSearchChunks: the cutover once no process of a build that reads
// document_search alone is in the fleet, processes.EarlierSearchChunks, and the fill),
// until the fill is done and the cutover set, or ctx ends. It takes no lease: each step locks the
// cutover row without waiting, so the processes of a roll take turns, step by step. A failed step is
// logged and tried again after issueSpecSearchBusyRetry; a waiting one after issueSpecSearchWaitRetry.
func RunDocumentSearchChunkPasses(ctx context.Context, database *store.Store) {
	for ctx.Err() == nil {
		step, err := database.StepDocumentSearchChunks(ctx, processes.EarlierSearchChunks)
		var wait time.Duration
		switch {
		case err != nil:
			if ctx.Err() == nil && !errors.Is(err, store.ErrSearchChunksBusy) {
				slog.Error("dispatch: a step of the document search passes failed; it is tried again", "error", err)
			}
			wait = issueSpecSearchBusyRetry
		case step.Done:
			return
		case step.Waiting:
			wait = issueSpecSearchWaitRetry
		case step.Cut:
			slog.Info("dispatch: the document search cutover is set; a version insert writes the document's owed row alone")
		}
		if wait > 0 && clock.Real().Sleep(ctx, duty.Jittered(wait)) != nil {
			return
		}
	}
}

// RunItemSearchChunkFill makes the item fill, one step at a time (store.StepItemSearchChunks: each
// item stored over store.SearchItemsRowLexemeBound before search_items_chunk_owed is owed its
// build), until the fill is done or ctx ends. It takes no lease: each step locks the item family's
// cutover row without waiting, so the processes of a roll take turns, step by step. A failed step is
// logged and tried again after issueSpecSearchBusyRetry.
func RunItemSearchChunkFill(ctx context.Context, database *store.Store) {
	for ctx.Err() == nil {
		step, err := database.StepItemSearchChunks(ctx)
		switch {
		case err != nil:
			if ctx.Err() == nil && !errors.Is(err, store.ErrSearchChunksBusy) {
				slog.Error("dispatch: a step of the item search fill failed; it is tried again", "error", err)
			}
			if clock.Real().Sleep(ctx, duty.Jittered(issueSpecSearchBusyRetry)) != nil {
				return
			}
		case step.Done:
			return
		}
	}
}
