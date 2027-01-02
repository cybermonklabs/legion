package documents

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	fileTextFreshGap   = 250 * time.Millisecond
	fileTextBacklogGap = searchkit.SearchItemsWorkerGap

	fileTextBacklogItemWait = 2 * time.Minute

	// kept for one release: file-search-roll-repair
	fileTextRollRetry = 10 * time.Second
)

// FileTextWakes are the wakes of the file text extractor's two lanes, registered on the process's
// listener hub before the hub runs (cmd/dispatch's configureWakes): Fresh and Backlog each on
// events.SearchQueueChannel, and Membership on processes.MembershipChannel. events.LogWaker signals
// the first for each event and while the search items queue holds a row. The event counts: a version
// commits with its event, and the search items worker can take the version's row before LogWaker
// looks for it, so a version written without an event can wait for the next write.
type FileTextWakes struct {
	Fresh, Backlog <-chan struct{}
	// kept for one release: file-search-roll-repair
	Membership <-chan struct{}
}

// RunFileTextExtractor writes the file text that uploads did not (store.ExtractFileTexts): the
// version of each file stored before migration 20261224024627, and each version the release before
// this one inserts during a roll. It runs two woken loops (duty.RunWoken) until ctx ends, split at
// the moment it starts on the database's clock (store.FileTextLane): the fresh lane reads the
// versions owed since then, the backlog lane those owed before, so a new version never waits behind
// the files stored before the migration. objects is the file store a row with no bytes is read
// from, nil where none is configured, and commit the build this process serves. The boot starts it
// in every process whose roles include worker (cmd/dispatch/roles.go), as it starts the search items
// worker that writes what it queues.
//
// Each lane runs one pass at start, one on each of its wakes, and one when its rows are next due
// (store.FileTextDue): the end of another claim, a stopped process's or a failed read's backoff,
// and the backlog's turn. With nothing owed it holds no timer and sends no statement; a wake that
// owes it nothing costs one read.
//
// The backlog lane writes one file's text in a turn, or queues the items of several files whose
// text is stored, and the turn that every process's backlog lane shares ends a pause ahead that
// keeps them all together to 250,000 bytes a second of the text that a search reads, at most 64 KiB
// of each file (store.RunFileTextBacklogTurn). Before its next turn it waits until the search items
// queue holds none of its own last files' items, for two minutes at most, since an item that cannot
// be written stays queued, and then for pause, which returns once the database is not busy. The
// worker writes the files' items under the lock every search write waits for and holds it in
// proportion to the text, one to three seconds for each MiB of prose or of a log. It writes other
// rows first and bounds a batch of files by its time (store.TryDrainSearchItemsQueue), so a
// person's comment waits behind one such batch at most.
//
// The backlog lane runs only while every live process serves commit (processes.EveryLiveServes),
// and at its start and after each change of the registry's members it first owes, with
// store.FileSearchAll alone, the item of each text file the search table lacks
// (store.OweFileSearchItemsMissing): a process with another FileSearch leaves files out, and the
// search items worker of a release before this one reads no file, so it deletes the item of a file
// whose queue row it takes.
// While another build serves it looks again every 10 s, since a process whose heartbeat lapses
// notifies nothing.
//
// It takes no lease of the lease pool. Such a lease holds a connection for the whole pass
// (duty.Exclusive), and a pass waits on the file store. Each batch claims its rows in one statement
// for a minute, holds no connection while it reads a file, and writes a result only while the row
// still owes that version.
func RunFileTextExtractor(ctx context.Context, database *store.Store, objects files.Store, commit string, pause func(context.Context) error, wakes FileTextWakes) { // kept for one release: file-search-roll-repair
	// kept for one release: file-search-roll-repair
	extractor := &fileTextExtractor{database: database, open: fileObjectOpener(objects), commit: commit, pause: pause, clock: clock.Real()}
	var lanes duty.Work
	// kept for one release: file-search-roll-repair
	for _, lane := range []duty.WokenLoop{extractor.fresh(wakes.Fresh), extractor.backlog(ctx, wakes.Backlog, wakes.Membership)} {
		lanes.Go(func() { duty.RunWoken(ctx, lane) })
	}
	lanes.Wait()
}

type fileTextExtractor struct {
	database *store.Store
	open     store.FileObjectOpener
	// kept for one release: file-search-roll-repair
	commit string
	pause  func(context.Context) error
	clock  clock.Clock

	mu    sync.Mutex
	since time.Time
}

func (e *fileTextExtractor) lanesSince(ctx context.Context) (time.Time, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.since.IsZero() {
		since, err := e.database.FileTextLaneStart(ctx)
		if err != nil {
			return time.Time{}, err
		}
		e.since = since
	}
	return e.since, nil
}

func (e *fileTextExtractor) loop(lane string, wake <-chan struct{}, gap time.Duration, pass func(context.Context) (time.Time, error)) duty.WokenLoop {
	retry := duty.Backoff{First: searchkit.SearchItemsWorkerRetry, Max: searchkit.SearchItemsWorkerRetryMax}
	return duty.WokenLoop{Wake: wake, MinGap: gap, Clock: e.clock, Pass: func(ctx context.Context) time.Time {
		next, err := pass(ctx)
		if err == nil || ctx.Err() != nil {
			retry.Reset()
			return next
		}
		slog.Error("dispatch: a file text extractor pass failed; what it claimed is claimed again once the claim ends", "lane", lane, "error", err)
		return e.clock.Now().Add(retry.Next())
	}}
}

func (e *fileTextExtractor) fresh(wake <-chan struct{}) duty.WokenLoop {
	return e.loop("fresh", wake, fileTextFreshGap, func(ctx context.Context) (time.Time, error) {
		since, err := e.lanesSince(ctx)
		if err != nil {
			return time.Time{}, err
		}
		lane := store.FileTextLane{Since: since}
		for {
			next, now, err := e.due(ctx, lane)
			if err != nil || !now {
				return next, err
			}
			result, err := e.database.ExtractFileTexts(ctx, e.open, lane)
			if err != nil || result.Claimed == 0 {
				return next, err
			}
		}
	})
}

func (e *fileTextExtractor) backlog(ctx context.Context, wake, membership <-chan struct{}) duty.WokenLoop { // kept for one release: file-search-roll-repair
	// kept for one release: file-search-roll-repair
	var membersChanged atomic.Bool
	membersChanged.Store(true)
	// kept for one release: file-search-roll-repair
	saidHeld := false
	var wrote []string
	var waitUntil time.Time
	// kept for one release: file-search-roll-repair
	return e.loop("backlog", duty.MergeWakes(ctx, wake, duty.FlagOnWake(ctx, membership, &membersChanged)), fileTextBacklogGap, func(ctx context.Context) (time.Time, error) {
		since, err := e.lanesSince(ctx)
		if err != nil {
			return time.Time{}, err
		}
		// kept for one release: file-search-roll-repair
		if membersChanged.Swap(false) {
			uniform, err := e.oweItemsAfterRoll(ctx)
			if err != nil || !uniform {
				membersChanged.Store(true)
			}
			if err != nil {
				return time.Time{}, err
			}
			if !uniform {
				if !saidHeld {
					slog.Info("dispatch: the file text extractor's backlog lane waits until no process of another build serves", "commit", e.commit)
				}
				saidHeld = true
				return e.clock.Now().Add(fileTextRollRetry), nil
			}
			saidHeld = false
		}
		for {
			next, now, err := e.due(ctx, store.FileTextLane{Since: since, Backlog: true})
			if err != nil || !now {
				return next, err
			}
			if len(wrote) > 0 && e.clock.Now().Before(waitUntil) {
				queued, err := e.database.DocumentItemsQueued(ctx, wrote)
				if err != nil || queued {
					return next, err
				}
			}
			if e.pause != nil {
				if err := e.pause(ctx); err != nil {
					return time.Time{}, err
				}
			}
			// kept for one release: file-search-roll-repair
			if membersChanged.Load() {
				return e.clock.Now(), nil
			}
			result, err := e.database.RunFileTextBacklogTurn(ctx, e.open, since)
			wrote, waitUntil = result.Texts, e.clock.Now().Add(fileTextBacklogItemWait)
			if err != nil || len(result.Wrote) == 0 {
				return next, err
			}
		}
	})
}

func (e *fileTextExtractor) due(ctx context.Context, lane store.FileTextLane) (next time.Time, now bool, err error) {
	wait, owed, err := e.database.FileTextDue(ctx, lane)
	if err != nil || !owed {
		return time.Time{}, false, err
	}
	return e.clock.Now().Add(wait), wait <= 0, nil
}

// kept for one release: file-search-roll-repair
func (e *fileTextExtractor) oweItemsAfterRoll(ctx context.Context) (uniform bool, err error) {
	uniform, err = processes.EveryLiveServes(ctx, e.database.Pool, e.commit)
	if err != nil || !uniform {
		return false, err
	}
	owed, err := e.database.OweFileSearchItemsMissing(ctx)
	if err != nil {
		return false, err
	}
	if owed > 0 {
		slog.Info("dispatch: the file text extractor owes the search items of files the search table lacks", "files", owed)
	}
	return true, nil
}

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
