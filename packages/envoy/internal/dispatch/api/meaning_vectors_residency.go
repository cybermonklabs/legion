package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MeaningVectorResidency prewarms the project partitions of meaning_vectors into the database's
// shared buffers and holds which are warm. The database holds the answer a search acts on: a pass
// records each partition it read, by its files, in meaning_vectors_residency under the epoch of
// the server's current start (store.RecordMeaningVectorResidency), and a search walks a
// project's graph only where the catalog, read in the search's own transaction, still finds that
// record and the project's dirty rows do not take the graph out of search (meaningVectorProjects).
// Crash recovery truncates the unlogged record as it empties shared buffers, and a clean restart
// leaves an epoch of another start, so after either no graph is walked until a pass reads it again.
// A write that hides an owner from its project's readers writes a dirty row in its own transaction
// with the copies it hid there, and the project's graph stays walked until the copies counted by the
// rows no build of it has passed reach store.MeaningVectorHiddenCopiesCap; then it is not walked
// again until the index upkeep has rebuilt it past them (Prewarm). This process's state is the
// pass's last reading of it, which a search reads before it takes a meaning slot or a transaction
// (meaningVectorCandidates).
//
// A fully cold walk of the largest partition took 59 s on the production-shaped seeded corpus of
// 2026-12-09, four times the statement's bound, so a partition no pass has read keeps the meaning
// half it had before the arm: its documents and comments are ranked by their keyword arms and by
// the meaning of their own windows (searchOwnWindowLegs).
//
// The zero value holds nothing warm. A nil residency is a server with no arm (Deps.MeaningVectors).
type MeaningVectorResidency struct {
	warm atomic.Pointer[meaningVectorsWarm]
	// refreshed is when a pass last began to read every warm partition again, unavailable that a
	// pass found pg_prewarm missing and not creatable, which it logs once, and unowned the dirty
	// partitions a pass found no index upkeep owns, each of which it warns of once. Only Prewarm's
	// one goroutine reads or writes them.
	refreshed   time.Time
	unavailable bool
	unowned     map[string]struct{}
}

// meaningVectorsWarm is one published state: the projects whose partitions the database last
// recorded as read (store.MeaningVectorIndex.Resident).
type meaningVectorsWarm struct {
	projects map[string]struct{}
}

// NewMeaningVectorResidency is a residency that holds no partition warm.
func NewMeaningVectorResidency() *MeaningVectorResidency { return &MeaningVectorResidency{} }

const (
	// meaningVectorPrewarmEvery is how often RunMeaningVectorPrewarm reads the catalog for a graph
	// built, rebuilt or dropped, a restart or a crash since its last pass, the index build's own
	// cadence (RunMeaningVectorIndexBuild).
	meaningVectorPrewarmEvery = time.Minute
	// meaningVectorRefreshEvery is how often a pass reads every warm partition again, which puts
	// back any page evicted since and marks each page used. A read of a page in shared buffers is
	// a hit, so a warm partition costs a pass CPU and no I/O. A pass that begins a refresh starts
	// the next interval, whether or not it reads every partition, so a partition that stays cold
	// does not make every pass read the warm ones again.
	meaningVectorRefreshEvery = 10 * time.Minute
	// meaningVectorPrewarmBound bounds one pass, the startup pass among them: a partition the pass
	// has not read by then stays cold, and the next pass reads the cold partitions before it reads
	// any warm one again. A pass reads each partition in sequence and the rows a walk reads beside
	// it by index probes, one page a probe. On 16 vCPU with the files out of the page cache, a pass
	// over the 2,963 MB of partitions and 2,725 MB of rows of the production-shaped seeded corpus of
	// 2026-12-09 took 2 min 26 s to 2 min 36 s; production's estimated 4.25 million windows are about
	// 12 times as many, about 30 minutes, so the startup pass there reads about a third and the next
	// two passes the rest.
	meaningVectorPrewarmBound = 10 * time.Minute
	// meaningVectorRowsBatch is how many windows one statement of the rows prewarm reads the rows of
	// (prewarmMeaningVectorRows), each in a transaction of its own, so that no pass holds a snapshot
	// for minutes: the owner repair waits for every transaction older than its move, and vacuum
	// keeps every row version a snapshot may still read.
	meaningVectorRowsBatch = 2000

	// meaningVectorWantedWarnAfter is how long after the want it still waits on a partition out of
	// search (store.MeaningVectorCleanWanted) is warned of, counted from that want's own time
	// (store.MeaningVectorClean.WantedSince), not from a dirty row that may have stood below the
	// cap for days. A wanted rebuild goes before the upkeep's other work, but it waits for the
	// statement running when it was asked for and for the cleanup a due cycle owes. The decision
	// record's own worst legitimate wait is an embeddings cycle, 3.2 to 8.1 h at production's
	// inferred factor, and then the partition's own rebuild, about 11 h in all
	// (dispatch://INFRA-8556/artifact/meaning-arm-threshold-decision-md). 14 hours leaves that
	// case room: a partition waiting longer waits on an upkeep that is paused, refused by a guard
	// or failing.
	meaningVectorWantedWarnAfter = 14 * time.Hour
)

// Log lines of the prewarm, which an operator greps for.
const (
	meaningVectorPrewarmStartLine        = "dispatch: prewarming meaning vector partitions"
	meaningVectorPrewarmDoneLine         = "dispatch: prewarmed meaning vector partitions; a search walks their graphs"
	meaningVectorPrewarmFailedLine       = "dispatch: prewarming a meaning vector partition failed; a search ranks its documents and comments as before until a later pass reads it"
	meaningVectorPrewarmUnavailableLine  = "dispatch: meaning vector partitions cannot be prewarmed: pg_prewarm is not installed and this login may not create it; a search ranks documents and comments as before"
	meaningVectorPrewarmReadFailedLine   = "dispatch: reading the meaning vector graphs to prewarm failed"
	meaningVectorPrewarmStaleLine        = "dispatch: a prewarmed meaning vector partition changed or the server restarted while it was read; a later pass reads it again"
	meaningVectorSettleFailedLine        = "dispatch: settling the dirty rows of a walked meaning vector partition failed; its graph stays walked and a later pass settles them"
	meaningVectorCleanFailedLine         = "dispatch: cleaning a meaning vector partition out of search failed; it stays out of search and a later pass cleans it"
	meaningVectorMarkGraphlessFailedLine = "dispatch: marking the dirty rows of meaning vector partitions with no graph yet failed; a later pass marks them"
	meaningVectorCleanCoveredLine        = "dispatch: a rebuild of a meaning vector partition's graph passed some of the hidden copies that took it out of search; a later pass counts the copies the rest hide before it asks for another"
	meaningVectorCleanHeldLine           = "dispatch: a meaning vector partition out of search is not clean yet: a transaction older than its mark is open, so a rebuild begun now could still hold a copy its dirty rows cover; a later pass asks for one once it ends"
	meaningVectorCleanWantedLine         = "dispatch: a meaning vector partition out of search waits for the rebuild of its graph it asked the index upkeep for; its project's documents and comments are ranked without the graph until then"
	meaningVectorNoUpkeepLine            = "dispatch: no index upkeep owns a meaning vector partition out of search, so nothing rebuilds its graph past its hidden owners; its project's documents and comments are ranked without the graph"
)

// meaningVectorCleanHeldLongLine and meaningVectorCleanWantedLongLine warn of a partition held
// longer than the repair's stall bound after the write that took it out of search, or waiting
// longer than meaningVectorWantedWarnAfter after the want it waits on.
var (
	meaningVectorCleanHeldLongLine = fmt.Sprintf("dispatch: a meaning vector partition out of search is still not clean %d minutes after the write that took it out: a transaction older than its mark is open, likely a long one; its project's documents and comments are ranked without the graph until it ends and the index upkeep rebuilds the graph",
		int(store.MeaningVectorRepairStallBound/time.Minute))
	meaningVectorCleanWantedLongLine = fmt.Sprintf("dispatch: a meaning vector partition out of search has waited over %d hours for the rebuild it asked the index upkeep for, which is paused, refused by a guard or failing; its project's documents and comments are ranked without the graph until the rebuild",
		int(meaningVectorWantedWarnAfter/time.Hour))
)

// RunMeaningVectorPrewarm prewarms meaning vector partitions at start, under
// meaningVectorPrewarmBound, and every meaningVectorPrewarmEvery after it, until ctx ends.
func RunMeaningVectorPrewarm(ctx context.Context, database *store.Store, residency *MeaningVectorResidency) {
	c := clock.Real()
	for ctx.Err() == nil {
		residency.Prewarm(ctx, database, meaningVectorPrewarmBound)
		if c.Sleep(ctx, meaningVectorPrewarmEvery) != nil {
			return
		}
	}
}

// Prewarm is one pass of RunMeaningVectorPrewarm, bounded by bound. It reads the epoch of the
// server's current start (store.MeaningVectorResidencyEpoch) and then the graphs a search may
// walk, each with whether the database records it as read and whether its project's dirty rows
// take it out of search (store.ReadMeaningVectorIndexes), and publishes the ones it may walk.
//
// A partition whose dirty rows, the hides since a build of its graph last passed them, count fewer
// copies than the cap (store.MeaningVectorHiddenCopiesCap) is walked as a clean one is. Once each
// repair the transactions of its rows queued has swept the owner's copies, the pass marks the rows
// and deletes those the graph's builds have passed, and asks for no rebuild
// (store.CleanMeaningVectorPartition). A partition whose rows reach the cap is out of search: it
// waits for those repairs, then the pass asks whether a build of its graph has passed its rows, and
// asks the index upkeep for a rebuild where none has; a partition it finds clean is read with the
// cold ones, and one it does not stays out of search and is logged. The pass also marks the rows of
// a partition with no graph yet (store.MarkGraphlessMeaningVectorDirtyRows), so the graph's first
// build covers them.
//
// The pass then reads into shared buffers, smallest first, each partition not resident, and, at
// most every meaningVectorRefreshEvery, each resident one after them: the partition and its graph
// (store.PrewarmMeaningVectorPartition), then every row a search with the arms reads beside it
// (prewarmMeaningVectorRows). It records each partition under the epoch as soon as it is read,
// which records nothing where a crash or a restart since the pass began replaced the epoch or a
// rebuild replaced a file, and publishes it. A partition the bound or a failure leaves unread stays
// out of search until a later pass. Only one goroutine calls Prewarm at a time.
func (r *MeaningVectorResidency) Prewarm(ctx context.Context, database *store.Store, bound time.Duration) {
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	epoch, err := database.MeaningVectorResidencyEpoch(bounded)
	if err != nil {
		if bounded.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return
	}
	indexes, err := store.ReadMeaningVectorIndexes(bounded, database.Pool, nil)
	if err != nil {
		if bounded.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return
	}
	if _, err := database.MarkGraphlessMeaningVectorDirtyRows(bounded); err != nil && bounded.Err() == nil {
		slog.Warn(meaningVectorMarkGraphlessFailedLine, "error", err)
	}
	warm := map[string]struct{}{}
	var out, below, cold, again []store.MeaningVectorIndex
	var repairing []string
	refresh := time.Since(r.refreshed) >= meaningVectorRefreshEvery
	for _, index := range indexes {
		if index.OutOfSearch {
			if index.RepairsPending {
				repairing = append(repairing, index.Project)
			} else {
				out = append(out, index)
			}
			continue
		}
		if len(index.Dirty) > 0 && !index.RepairsPending {
			below = append(below, index)
		}
		switch {
		case !index.Resident:
			cold = append(cold, index)
		case refresh:
			warm[index.Project] = struct{}{}
			again = append(again, index)
		default:
			warm[index.Project] = struct{}{}
		}
	}
	r.publish(warm)
	if refresh {
		r.refreshed = time.Now()
	}
	for _, index := range below {
		r.settle(bounded, database, index)
	}
	var cleaned, left []string
	for _, index := range out {
		if r.clean(bounded, database, index) {
			cleaned = append(cleaned, index.Project)
			cold = append(cold, index)
		} else {
			left = append(left, index.Project)
		}
	}
	todo := append(cold, again...)
	if len(todo) == 0 {
		return
	}
	var bytes int64
	for _, index := range todo {
		bytes += index.Bytes
	}
	started := time.Now()
	slog.Info(meaningVectorPrewarmStartLine, "partitions", len(todo), "cold", len(cold), "cleaned", cleaned,
		"repairing", repairing, "bytes", bytes, "bound", bound.String())
	var warmed []string
	var blocks, windows int64
	for _, index := range todo {
		n, rows, recorded, unavailable := r.read(bounded, database, index, epoch)
		if unavailable {
			return
		}
		if !recorded {
			left = append(left, index.Project)
			continue
		}
		blocks, windows = blocks+n, windows+rows
		warmed = append(warmed, index.Project)
		warm[index.Project] = struct{}{}
		r.publish(warm)
	}
	slog.Info(meaningVectorPrewarmDoneLine, "warmed", warmed, "cleaned", cleaned, "cold", left, "blocks", blocks, "windows", windows,
		"took", time.Since(started).String(), "bound_passed", bounded.Err() != nil)
}

// settle runs the clean of index, a partition walked with dirty rows below the cap
// (store.CleanMeaningVectorPartition), which marks its rows and deletes those a build of its graph
// has passed, the store's first and the index upkeep's rebuilds alike, asking for no rebuild. It
// logs a failure alone: the graph stays walked either way.
func (r *MeaningVectorResidency) settle(ctx context.Context, database *store.Store, index store.MeaningVectorIndex) {
	if _, err := database.CleanMeaningVectorPartition(ctx, index); err != nil && ctx.Err() == nil {
		slog.Warn(meaningVectorSettleFailedLine, "partition", index.Table, "error", err)
	}
}

// clean runs the clean of index, a partition its dirty rows took out of search
// (store.CleanMeaningVectorPartition), and answers whether it found the partition clean. It logs
// every other outcome: a covered, a held or a wanted partition at INFO, a held one as a warning
// once the write that took the partition out of search is older than the repair's stall bound, a
// wanted one as a warning once the want it waits on is older than meaningVectorWantedWarnAfter, and
// a partition no index upkeep owns as a warning, once a process.
func (r *MeaningVectorResidency) clean(ctx context.Context, database *store.Store, index store.MeaningVectorIndex) bool {
	clean, err := database.CleanMeaningVectorPartition(ctx, index)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(meaningVectorCleanFailedLine, "partition", index.Table, "error", err)
		}
		return false
	}
	attrs := []any{"partition", index.Table, "outcome", clean.Outcome.String(), "hidden_copies", index.HiddenCopies,
		"uncounted", index.HiddenUncounted, "mark", clean.Mark, "horizon", clean.Horizon, "forgotten", clean.Forgotten,
		"xmin", clean.Xmin, "dirty_through", index.DirtyThrough, "dirty_since", index.DirtySince,
		"dirty_latest", index.DirtyLatest, "wanted_since", clean.WantedSince}
	switch clean.Outcome {
	case store.MeaningVectorCleaned:
		return true
	case store.MeaningVectorCleanCovered:
		slog.Info(meaningVectorCleanCoveredLine, attrs...)
	case store.MeaningVectorCleanHeld:
		// The write that took the partition out of search is its newest dirty row: its older rows
		// may have stood below the cap for days, and say nothing about this wait.
		if time.Since(index.DirtyLatest) > store.MeaningVectorRepairStallBound {
			slog.Warn(meaningVectorCleanHeldLongLine, attrs...)
		} else {
			slog.Info(meaningVectorCleanHeldLine, attrs...)
		}
	case store.MeaningVectorCleanWanted:
		// The wait is the want's own age: the rebuild it asks for is what the partition waits on.
		if !clean.WantedSince.IsZero() && time.Since(clean.WantedSince) > meaningVectorWantedWarnAfter {
			slog.Warn(meaningVectorCleanWantedLongLine, attrs...)
		} else {
			slog.Info(meaningVectorCleanWantedLine, attrs...)
		}
	case store.MeaningVectorCleanNoUpkeep:
		if _, warned := r.unowned[index.Table]; !warned {
			slog.Warn(meaningVectorNoUpkeepLine, attrs...)
			if r.unowned == nil {
				r.unowned = map[string]struct{}{}
			}
			r.unowned[index.Table] = struct{}{}
		}
	default:
		slog.Warn(meaningVectorCleanFailedLine, "partition", index.Table,
			"error", fmt.Sprintf("the clean answered the outcome %q (%d)", clean.Outcome, clean.Outcome))
	}
	return false
}

// read reads index's partition and its graph into shared buffers, then every row a search with the
// arms reads beside it, and records it under epoch, all under at. It answers the blocks and windows
// read and whether it recorded the partition, and unavailable where pg_prewarm is missing and cannot
// be made, which it logs once.
func (r *MeaningVectorResidency) read(at context.Context, database *store.Store, index store.MeaningVectorIndex, epoch string) (blocks, windows int64, read, unavailable bool) {
	n, err := database.PrewarmMeaningVectorPartition(at, index)
	if errors.Is(err, store.ErrMeaningVectorPrewarmUnavailable) {
		if !r.unavailable {
			slog.Warn(meaningVectorPrewarmUnavailableLine, "error", err)
			r.unavailable = true
		}
		return 0, 0, false, true
	}
	var rows int64
	if err == nil {
		rows, err = prewarmMeaningVectorRows(at, database, index.Project)
	}
	var recorded bool
	if err == nil {
		recorded, err = database.RecordMeaningVectorResidency(at, index, epoch)
	}
	if err != nil || !recorded {
		if err != nil && at.Err() == nil {
			slog.Warn(meaningVectorPrewarmFailedLine, "partition", index.Table, "error", err)
		} else if err == nil {
			slog.Warn(meaningVectorPrewarmStaleLine, "partition", index.Table)
		}
		return 0, 0, false, false
	}
	return n, rows, true, false
}

// prewarmMeaningVectorRows reads every row a search with the arms reads beside project's partition
// (meaningVectorRowsSQL) into shared buffers, meaningVectorRowsBatch windows a transaction, and
// answers the windows it read them for. A walk reads one owner, its issue and document, the
// owner's graph_nodes row, the graph_nodes row of each block the window covers and the window's
// source embeddings row for each window it visits; a graph prewarmed without them left the first
// search after a restart reading them from disk, up to 17.7 s on the production-shaped seeded
// corpus of 2026-12-09, past the statement's bound. The read runs with hash and merge joins off, so
// each row is reached by the index probe a walk makes, and with no credential, so a node reserved
// for its author is read and not admitted, as a walk reads it.
func prewarmMeaningVectorRows(ctx context.Context, database *store.Store, project string) (int64, error) {
	var windows int64
	for _, kind := range []string{refs.DocumentWindowKind, refs.ItemComment.WindowKind()} {
		statement := meaningVectorRowsSQL(kind)
		for last := ""; ; {
			read, next, err := prewarmMeaningVectorRowsBatch(ctx, database, statement, project, last)
			if err != nil {
				return windows, fmt.Errorf("prewarm the rows of meaning vector partition of %s: %w", project, err)
			}
			windows += read
			if read < meaningVectorRowsBatch {
				break
			}
			last = next
		}
	}
	return windows, nil
}

// prewarmMeaningVectorRowsBatch runs statement (meaningVectorRowsSQL) for the windows of project
// after last, in a transaction of its own, and answers how many windows it read and the last one.
func prewarmMeaningVectorRowsBatch(ctx context.Context, database *store.Store, statement, project, last string) (int64, string, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := store.SetMeaningVectorPassApplicationName(ctx, tx); err != nil {
		return 0, "", err
	}
	for _, setting := range []string{"set local enable_hashjoin = off", "set local enable_mergejoin = off", "set local statement_timeout = '60s'"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return 0, "", err
		}
	}
	var read, joined int64
	var next *string
	if err := tx.QueryRow(ctx, statement, project, refs.VisibilityArg(model.Actor{}), last, meaningVectorRowsBatch).Scan(&read, &next, &joined); err != nil {
		return 0, "", err
	}
	if next == nil {
		return read, last, nil
	}
	return read, *next, nil
}

func (r *MeaningVectorResidency) publish(projects map[string]struct{}) {
	r.warm.Store(&meaningVectorsWarm{projects: maps.Clone(projects)})
}
