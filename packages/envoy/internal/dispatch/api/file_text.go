package api

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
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
// comes back full (store.FileTextBatch, store.FileTextBacklogBatch), and reads one file at a time,
// so the file store serves this process at most two reads at once. The backlog lane also waits for
// the search items worker to write the item of the file it last wrote and pauses by the text it
// wrote (extractFileTexts), so the backlog's search items do not hold up a person's write. objects
// is the file store a row with no bytes is read from, nil where none is configured. The boot
// starts it in every process (cmd/dispatch/startup_store_loops.go).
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
// The backlog lane starts only once no process of another build than commit serves
// (processes.Live, read every fileTextRollCheckInterval), and then first owes the item of every
// file in state text that the search table lacks (store.OweFileSearchItemsMissing). During a roll
// the release before's search items worker, which reads no file, takes a file's queue row and
// deletes its item, so a file the extractor or an upload wrote then would stay out of search; once
// that build is gone, the owed table brings each such file back, one at a time.
//
// A batch that fails is logged and its claimed rows wait out their claim; ctx ending is how the
// loop stops and is no failure.
func RunFileTextExtractor(ctx context.Context, database *store.Store, objects files.Store, commit string) {
	open := fileObjectOpener(objects)
	since, ok := fileTextLanesStart(ctx, database)
	if !ok {
		return
	}
	var lanes sync.WaitGroup
	lanes.Add(2)
	go func() {
		defer lanes.Done()
		runFileTextLane(ctx, database, open, store.FileTextLane{Since: since})
	}()
	go func() {
		defer lanes.Done()
		if !awaitOneBuild(ctx, database, commit) {
			return
		}
		switch owed, err := database.OweFileSearchItemsMissing(ctx); {
		case err != nil && ctx.Err() == nil:
			slog.Error("dispatch: the file text extractor could not owe the search items the search table lacks; a later process start owes them", "error", err)
		case owed > 0:
			slog.Info("dispatch: the file text extractor owes the search items of files the search table lacks", "files", owed)
		}
		runFileTextLane(ctx, database, open, store.FileTextLane{Since: since, Backlog: true})
	}()
	lanes.Wait()
}

// fileTextRollCheckInterval is how often the backlog lane reads the live processes while a
// process of another build serves (awaitOneBuild). A roll ends within the app Deployment's
// progress deadline, minutes, so a read every 10 s starts the backlog soon after it and costs
// one small read.
const fileTextRollCheckInterval = 10 * time.Second

// awaitOneBuild waits until processes.Live lists no process serving a commit other than commit,
// reading it every fileTextRollCheckInterval, and answers false when ctx ends first. An empty
// commit is one build with every other empty commit.
func awaitOneBuild(ctx context.Context, database *store.Store, commit string) bool {
	for logged := false; ; {
		live, err := processes.Live(ctx, database.Pool)
		other := err != nil
		for _, process := range live {
			if process.Commit != commit {
				other = true
				break
			}
		}
		if !other {
			return true
		}
		if err != nil && !logged && ctx.Err() == nil {
			slog.Error("dispatch: the file text extractor's backlog lane could not read the live processes; it reads them again", "error", err)
			logged = true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(fileTextRollCheckInterval):
		}
	}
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

// fileTextBacklogPausePerMiB is how long the backlog lane waits after a batch for each MiB of text
// it wrote, before it claims again. A file's search item holds the search items lock, which every
// search write's item waits for, for about 0.6 to 2.4 s per MiB of its text (the size of one item
// in INFRA-9261's spec), and the backlog is thousands of files at once. The pause keeps the backlog
// to a small share of that lock's time, so a person's write rarely meets a backlog item in the
// worker's batch: TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency holds the writes
// to 2 s at p95 while the backlog reads 1 MiB logs. Two processes' backlog lanes may each add an
// item at once, which doubles the share at most.
const fileTextBacklogPausePerMiB = 10 * time.Second

// runFileTextLane runs lane's batches every fileTextExtractorInterval until ctx ends, and waits
// first for the pause a backlog batch answers (extractFileTexts).
func runFileTextLane(ctx context.Context, database *store.Store, open store.FileObjectOpener, lane store.FileTextLane) {
	tick := time.NewTicker(fileTextExtractorInterval)
	defer tick.Stop()
	var queued []string
	for {
		var pause time.Duration
		if pause, queued = extractFileTexts(ctx, database, open, lane, queued); pause > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// extractFileTexts runs lane's batches until one claims fewer than a full batch
// (store.FileTextBatch, store.FileTextBacklogBatch), fails, or ctx ends. The backlog lane runs a
// batch only once the search items worker has written the items of queued, the files its last
// batch wrote (store.DocumentItemsQueued), so the backlog has at most one item of its own in the
// queue, and people's writes beside it neither wait behind a queue of backlog items nor hold the
// backlog back. A backlog batch that claims no owed row queues instead the item of one file whose
// text was written before migration 20261218181249 (store.QueueOwedFileSearchItem), under the
// same wait. After a batch that wrote text or queued an item it answers the pause before its next
// one (fileTextBacklogPausePerMiB), and the files whose items it queued; the fresh lane answers
// neither.
func extractFileTexts(ctx context.Context, database *store.Store, open store.FileObjectOpener, lane store.FileTextLane, queued []string) (time.Duration, []string) {
	full := store.FileTextBatch
	if lane.Backlog {
		full = store.FileTextBacklogBatch
	}
	for ctx.Err() == nil {
		if lane.Backlog && len(queued) > 0 {
			waiting, err := database.DocumentItemsQueued(ctx, queued)
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("dispatch: the file text extractor's backlog lane could not read the search items queue; it reads it again at its next batch", "error", err)
				}
				return 0, queued
			}
			if waiting {
				return 0, queued
			}
			queued = nil
		}
		result, err := database.ExtractFileTexts(ctx, open, lane)
		if err == nil && lane.Backlog && result.Claimed == 0 {
			result, err = database.QueueOwedFileSearchItem(ctx)
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: a file text extractor batch failed; its claimed rows are claimed again once their claim lapses", "error", err)
			}
			return 0, queued
		}
		if lane.Backlog && len(result.Wrote) > 0 {
			return time.Duration(result.TextBytes) * fileTextBacklogPausePerMiB / (1 << 20), result.Wrote
		}
		if result.Claimed < full {
			return 0, queued
		}
	}
	return 0, queued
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
