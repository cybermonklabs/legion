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

// documentSearchBuildInterval is how often the document search build loop looks for an owed
// document while none is due: a second, so a save reaches the keyword readers about a second after
// its commit plus its build's units, as a write reaches search_items (searchItemsWorkerInterval).
const documentSearchBuildInterval = time.Second

// RunDocumentSearchBuilds makes, one unit at a time (store.BuildOwedDocumentSearch), the build of
// each document a version owes its search chunks, until ctx ends; while none is due it looks again
// every documentSearchBuildInterval. It takes no lease: a unit claims its document without waiting
// for one another process claimed, so the processes of a roll build different documents. A unit
// that met a held row is logged at DEBUG, any other failure at ERROR; its document is due again
// after its back-off. Cancellation is not a failure.
func RunDocumentSearchBuilds(ctx context.Context, database *store.Store) {
	for ctx.Err() == nil {
		build, err := database.BuildOwedDocumentSearch(ctx)
		if err != nil && ctx.Err() == nil {
			if errors.Is(err, store.ErrDocumentSearchBusy) {
				slog.Debug("dispatch: a document search build met a held row; its document is due again in a second", "error", err)
			} else {
				slog.Error("dispatch: a document search build failed; its document is due again after its back-off", "error", err)
			}
		}
		if build.Claimed {
			continue
		}
		if clock.Real().Sleep(ctx, documentSearchBuildInterval) != nil {
			return
		}
	}
}

// RunDocumentSearchChunkPasses makes the document search passes, one step at a time
// (store.StepDocumentSearchChunks: the cutover once no process of a build that reads
// document_search alone is in the fleet, processes.EarlierDocumentSearchChunks, and the fill),
// until the fill is done and the cutover set, or ctx ends. It takes no lease: each step locks the
// cutover row without waiting, so the processes of a roll take turns, step by step. A failed step is
// logged and tried again after issueSpecSearchBusyRetry; a waiting one after issueSpecSearchWaitRetry.
func RunDocumentSearchChunkPasses(ctx context.Context, database *store.Store) {
	for ctx.Err() == nil {
		step, err := database.StepDocumentSearchChunks(ctx, processes.EarlierDocumentSearchChunks)
		var wait time.Duration
		switch {
		case err != nil:
			if ctx.Err() == nil && !errors.Is(err, store.ErrDocumentSearchBusy) {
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
