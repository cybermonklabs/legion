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

// fileTextExtractorInterval is a quarter of the search items worker's gap: a version the release
// before this one inserted waits for the fresh lane and then for the worker, and the two waits in a
// row stay under the 2 s at p95 every search write is held to.
const fileTextExtractorInterval = 250 * time.Millisecond

// RunFileTextExtractor writes the file text that uploads did not (store.ExtractFileTexts): the
// version of each file stored before migration 20261224024627, and each version the release
// before this one inserts during a roll. It runs two lanes at once until ctx ends
// (store.FileTextLane), split at the moment it starts on the database's clock: the fresh lane
// claims the rows owed since then, the backlog lane the rows owed before. So a version the release
// before inserts while the backlog lane works through the files stored before the migration, one
// read of the file store each, is read by the fresh lane at once and never waits behind a backlog
// batch. Each lane runs a batch every fileTextExtractorInterval and another at once while one
// comes back full (store.FileTextBatch, store.FileTextBacklogBatch), and reads one file at a time,
// so the file store serves this process at most two reads at once. After a batch that wrote a
// file's text the backlog lane waits for the search items worker to write that file's item, and
// pauses by the text it wrote (extractFileTexts), so the backlog's search items do not hold up a
// person's write. objects is the file store a row with no bytes is read from, nil where none is
// configured. The boot starts it in every process (cmd/dispatch/startup_store_loops.go).
//
// It takes no lease. A lease is a session lock held on one connection for the whole pass
// (duty.Exclusive), and this pass waits on the network for as long as each read of the file store
// takes: on the shared pool that connection would be one fewer for every request for that long
// (store.Pool.Leases' comment), and on the lease pool it would be one more connection of every
// process (store.LeasePoolSize, whose headroom is zero). Nothing here needs one. Each batch, of
// either lane, claims its rows in one short statement (claimed_at, for a minute, `for update skip
// locked`), so two lanes and two processes read no file twice within a minute and a claim a stopped
// process left lapses on its own; it holds no transaction and no connection while it reads a file;
// and each write is made only while the row still owes the version read, so even two reads of one
// row write one right answer. That is the search items worker's shape (RunSearchItemsWorker):
// unleased in every process, its batches kept apart by the database itself.
//
// The backlog lane starts only once every live process serves commit (processes.EveryLiveServes,
// read every fileTextRollCheckInterval), and then first owes the item of every file in state text
// that the search table lacks (store.OweFileSearchItemsMissing). During a roll the release before's
// search items worker, which reads no file, takes a file's queue row and deletes its item, so a
// file the extractor or an upload wrote then would stay out of search; once that build is gone,
// the owed table brings each such file back, one at a time.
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

const fileTextRollCheckInterval = 10 * time.Second

// awaitOneBuild answers false when ctx ends first. It logs once that it waits, so a backfill held
// by a process that stays live, such as a stuck pod of the release before, says why it has not
// started.
func awaitOneBuild(ctx context.Context, database *store.Store, commit string) bool {
	for logged := false; ; {
		uniform, err := processes.EveryLiveServes(ctx, database.Pool, commit)
		if err == nil && uniform {
			return true
		}
		if !logged && ctx.Err() == nil {
			if err != nil {
				slog.Error("dispatch: the file text extractor's backlog lane could not read the live processes; it reads them again", "error", err)
			} else {
				slog.Info("dispatch: the file text extractor's backlog lane waits until no process of another build serves", "commit", commit)
			}
			logged = true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(fileTextRollCheckInterval):
		}
	}
}

// fileTextLanesStart answers false when ctx ends before a read of the database's clock succeeds.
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

// fileTextBacklogPausePerMiB keeps the backlog, thousands of files at once, to a few percent of the
// search items lock's time. The worker writes a file's item under that lock, which every search
// write's item waits for, and holds it in proportion to the text, whose words the triggers of
// search_items count twice: about 0.7 s for 1 MiB of prose, 1.3 s for 1 MiB of a service log or of
// JSON, and 3.5 s for 1 MiB of words no two alike, on a pod of two CPUs. The pause is set on the turn
// every process's backlog lane shares (store.EndFileTextBacklogTurn), since a pause of each process's
// own would double the share with two app pods.
const fileTextBacklogPausePerMiB = 30 * time.Second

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
// batch only once the search items worker has written the items of queued, the text files its last
// batch wrote (store.DocumentItemsQueued), so the backlog keeps at most one text file's item of its
// own in the queue, and people's writes beside it neither wait behind a queue of backlog items nor
// hold the backlog back; and only on the turn the backlog lanes of every process share
// (store.TakeFileTextBacklogTurn), which it ends the batch's pause ahead
// (fileTextBacklogPausePerMiB, store.EndFileTextBacklogTurn). A backlog batch first queues the
// item of one file whose text was written before migration 20261227205657
// (store.QueueOwedFileSearchItem), and claims an owed row only when no such file is left, under
// the same wait and turn. After a batch that wrote text, or queued the item of a file with text,
// it answers the pause it set and those files, whose items its next batch waits for; a batch that
// wrote only not_text rows queues their empty items, which the worker drops at once, so the lane
// neither waits for them nor pauses, and runs its next batch at once. The fresh lane answers
// neither.
func extractFileTexts(ctx context.Context, database *store.Store, open store.FileObjectOpener, lane store.FileTextLane, queued []string) (time.Duration, []string) {
	full := store.FileTextBatch
	if lane.Backlog {
		full = store.FileTextBacklogBatch
	}
	for ctx.Err() == nil {
		var turn store.FileTextBacklogTurn
		if lane.Backlog {
			if len(queued) > 0 {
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
			taken, took, err := database.TakeFileTextBacklogTurn(ctx, lane.Since)
			if err != nil || !took {
				if err != nil && ctx.Err() == nil {
					slog.Error("dispatch: the file text extractor's backlog lane could not take its turn; it tries again at its next batch", "error", err)
				}
				return 0, queued
			}
			turn = taken
		}
		// The backlog lane queues an owed item first: it needs no read of the file store, and a
		// file whose item a roll lost then comes back before the rest of the backfill.
		var result store.FileTextBatchResult
		var err error
		if lane.Backlog {
			result, err = database.QueueOwedFileSearchItem(ctx)
		}
		if err == nil && len(result.Wrote) == 0 {
			result, err = database.ExtractFileTexts(ctx, open, lane)
		}
		var pause time.Duration
		if lane.Backlog {
			pause = time.Duration(result.TextBytes) * fileTextBacklogPausePerMiB / (1 << 20)
			// A stopping process still ends its turn, so the other pod's lane does not wait out
			// the hold.
			endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if endErr := database.EndFileTextBacklogTurn(endCtx, turn, pause); endErr != nil {
				slog.Error("dispatch: the file text extractor's backlog lane could not end its turn; the turn comes back once its hold has passed", "error", endErr)
			}
			cancel()
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: a file text extractor batch failed; its claimed rows are claimed again once their claim lapses", "error", err)
			}
			return 0, queued
		}
		if lane.Backlog && len(result.Texts) > 0 {
			return pause, result.Texts
		}
		if result.Claimed < full && !(lane.Backlog && len(result.Wrote) > 0) {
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
