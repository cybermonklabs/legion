package api

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// fileTextExtractorInterval is how often the extractor claims the owed rows of file_text. A
// second, as the search items worker's, so a version the release before this one inserted, which
// writes no file text, has its text within about a second of its commit.
const fileTextExtractorInterval = time.Second

// RunFileTextExtractor writes the file text that uploads did not (store.ExtractFileTexts): the
// version of each file stored before migration 20261224024627, and each version the release
// before this one inserts during a roll. Every fileTextExtractorInterval it runs a batch, and runs
// another at once while a batch comes back full (store.FileTextBatch), until ctx ends. objects is
// the file store a row with no bytes is read from, nil where none is configured. The boot starts
// it in every process whose roles include worker (cmd/dispatch/roles.go).
//
// It takes no lease. A lease is a session lock held on one connection for the whole pass
// (duty.Exclusive), and this pass waits on the network for as long as each read of the file store
// takes: on the system pool that connection would be one fewer for the server's own work and the
// owner operations of every request for that long
// (store.Pool.Leases' comment), and on the lease pool it would be one more connection of every
// process (store.LeasePoolSize, whose headroom is zero). Nothing here needs one. Each batch claims
// its rows in one short statement (claimed_at, for a minute, `for update skip locked`), so two
// processes read no file twice within a minute and a claim a stopped process left lapses on its
// own; it holds no transaction and no connection while it reads a file; and each write is made
// only while the row still owes the version read, so even two reads of one row write one right
// answer. That is the search items worker's shape (RunSearchItemsWorker): it runs in every worker
// process with no lease of the lease pool, its batches kept apart by the database itself.
//
// A batch that fails is logged and its claimed rows wait out their claim; ctx ending is how the
// loop stops and is no failure.
func RunFileTextExtractor(ctx context.Context, database *store.Store, objects files.Store) {
	open := fileObjectOpener(objects)
	tick := time.NewTicker(fileTextExtractorInterval)
	defer tick.Stop()
	for {
		extractFileTexts(ctx, database, open)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// extractFileTexts runs the extractor's batches until one claims fewer than a full batch
// (store.FileTextBatch), fails, or ctx ends.
func extractFileTexts(ctx context.Context, database *store.Store, open store.FileObjectOpener) {
	for ctx.Err() == nil {
		claimed, err := database.ExtractFileTexts(ctx, open)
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
