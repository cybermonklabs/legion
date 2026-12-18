package api

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// fileTextExtractorInterval is how often each lane of the extractor claims its owed rows of
// file_text: a quarter of the search items worker's second, so a version the release before this
// one inserted, which writes no file text, reaches the search table within the fresh lane's
// quarter second and the worker's second after it, under the 2 s at p95 every write is held to
// (INFRA-9261 R5; TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency). At a second the
// two waits in a row came to 1.95 s at p95. A claim that finds nothing owed reads the partial index
// file_text_pending, which holds only the owed rows.
const fileTextExtractorInterval = 250 * time.Millisecond

// RunFileTextExtractor writes the file text that uploads did not (store.ExtractFileTexts): the
// version of each file stored before migration 20261218080735, and each version the release
// before this one inserts during a roll. It runs two lanes at once until ctx ends
// (store.FileTextLane), split at the moment it starts on the database's clock: the fresh lane
// claims the rows owed since then, the backlog lane the rows owed before. So a version the release
// before inserts while the backlog lane works through the files stored before the migration, one
// read of the file store each, is read by the fresh lane at once and never waits behind a backlog
// batch. Each lane runs a batch every fileTextExtractorInterval and another at once while one
// comes back full (store.FileTextBatch), and reads one file at a time, so the file store serves
// this process at most two reads at once. objects is the file store a row with no bytes is read
// from, nil where none is configured. The boot starts it in every process
// (cmd/dispatch/startup_store_loops.go).
//
// It takes no lease. A lease is a session lock held on one connection for the whole pass
// (duty.Exclusive), and this pass waits on the network for as long as each read of the file store
// takes: on the shared pool that connection would be one fewer for every request for that long
// (store.Pool.Leases' comment), and on the lease pool it would be one more connection of every
// process (store.LeasePoolSize, whose headroom is zero). Nothing here needs one. Each batch, of
// either lane, claims its rows in one short statement (claimed_at, for a minute, `for update skip
// locked`), so two lanes and two processes read no file twice within a minute and a claim a stopped
// process left lapses on its
// own; it holds no transaction and no connection while it reads a file; and each write is made
// only while the row still owes the version read, so even two reads of one row write one right
// answer. That is the search items worker's shape (RunSearchItemsWorker): unleased in every
// process, its batches kept apart by the database itself.
//
// A batch that fails is logged and its claimed rows wait out their claim; ctx ending is how the
// loop stops and is no failure.
func RunFileTextExtractor(ctx context.Context, database *store.Store, objects files.Store) {
	open := fileObjectOpener(objects)
	since, ok := fileTextLanesStart(ctx, database)
	if !ok {
		return
	}
	var lanes sync.WaitGroup
	for _, lane := range []store.FileTextLane{{Since: since}, {Since: since, Backlog: true}} {
		lanes.Add(1)
		go func() {
			defer lanes.Done()
			runFileTextLane(ctx, database, open, lane)
		}()
	}
	lanes.Wait()
}

// fileTextLanesStart reads the database's clock that splits the lanes (store.FileTextLaneStart),
// again every fileTextExtractorInterval while a read fails, and answers false when ctx ends first.
func fileTextLanesStart(ctx context.Context, database *store.Store) (time.Time, bool) {
	tick := time.NewTicker(fileTextExtractorInterval)
	defer tick.Stop()
	for logged := false; ; {
		since, err := database.FileTextLaneStart(ctx)
		if err == nil {
			return since, true
		}
		if !logged && ctx.Err() == nil {
			slog.Error("dispatch: the file text extractor could not read the database's clock to start its lanes; it tries again", "error", err)
			logged = true
		}
		select {
		case <-ctx.Done():
			return time.Time{}, false
		case <-tick.C:
		}
	}
}

// runFileTextLane runs lane's batches every fileTextExtractorInterval until ctx ends.
func runFileTextLane(ctx context.Context, database *store.Store, open store.FileObjectOpener, lane store.FileTextLane) {
	tick := time.NewTicker(fileTextExtractorInterval)
	defer tick.Stop()
	for {
		extractFileTexts(ctx, database, open, lane)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// extractFileTexts runs lane's batches until one claims fewer than a full batch
// (store.FileTextBatch), fails, or ctx ends.
func extractFileTexts(ctx context.Context, database *store.Store, open store.FileObjectOpener, lane store.FileTextLane) {
	for ctx.Err() == nil {
		claimed, err := database.ExtractFileTexts(ctx, open, lane)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: a file text extractor batch failed; its claimed rows are claimed again once their claim lapses", "error", err)
			}
			return
		}
		if claimed < store.FileTextBatch {
			return
		}
	}
}

// fileObjectOpener is the store's way to open the object objects holds under a hash
// (store.FileObjectOpener), nil where objects is: no file store is configured.
func fileObjectOpener(objects files.Store) store.FileObjectOpener {
	if objects == nil {
		return nil
	}
	return func(ctx context.Context, sha string) (io.ReadCloser, int64, error) {
		object, err := objects.Get(ctx, sha)
		if err != nil {
			return nil, 0, err
		}
		return object.Body, object.Size, nil
	}
}
