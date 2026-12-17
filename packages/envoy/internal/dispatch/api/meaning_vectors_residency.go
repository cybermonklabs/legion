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
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MeaningVectorResidency prewarms the project partitions of meaning_vectors into the database's
// shared buffers and holds which are warm. The database holds the answer a search acts on: a pass
// records each partition it read, by its files, in meaning_vectors_residency under the epoch of
// the server's current start (store.RecordMeaningVectorResidency), and a search walks a
// project's graph only where the catalog, read in the search's own transaction, still finds that
// record and no dirty row of the project (meaningVectorProjects). Crash recovery truncates the
// unlogged record as it empties shared buffers, and a clean restart leaves an epoch of another
// start, so after either no graph is walked until a pass reads it again. A write that hides an
// owner from its project's readers writes a dirty row in its own transaction, so the project's
// graph is not walked again until a pass has VACUUMed the partition after the owner's repair
// (Prewarm). This process's state is the pass's last reading of it, which a search reads before it
// takes a meaning slot or a transaction (meaningVectorCandidates).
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
	// pass found pg_prewarm missing and not creatable, and noUpkeep that a pass met a dirty
	// partition with no index upkeep to VACUUM it, each of which it logs once. Only Prewarm's one
	// goroutine reads or writes them.
	refreshed   time.Time
	unavailable bool
	noUpkeep    bool
}

// meaningVectorsWarm is one published state: the projects whose partitions the database last
// recorded as read (store.MeaningVectorIndex.Resident).
type meaningVectorsWarm struct {
	projects map[string]struct{}
}

// NewMeaningVectorResidency is a residency that holds no partition warm.
func NewMeaningVectorResidency() *MeaningVectorResidency { return &MeaningVectorResidency{} }

// MeaningVectorUpkeepVacuum is the partition VACUUM a clean asks for
// (store.MeaningVectorPartitionVacuum), run through upkeep's CleanupVacuum: under the index
// upkeep's one key, its guards, its bounds and its record, on its own connection, so the clean
// never runs beside a rebuild or a cycle's cleanup and a release's migration and index builds go
// before it. A nil upkeep is a nil vacuum, which leaves every dirty partition out of search.
func MeaningVectorUpkeepVacuum(upkeep *indexupkeep.Upkeep) store.MeaningVectorPartitionVacuum {
	if upkeep == nil {
		return nil
	}
	return func(ctx context.Context, table string) (store.MeaningVectorPartitionVacuumResult, error) {
		result, err := upkeep.CleanupVacuum(ctx, table)
		if err != nil {
			return store.MeaningVectorPartitionVacuumResult{}, err
		}
		outcome := store.MeaningVectorPartitionVacuumFailed
		switch result.Outcome {
		case indexupkeep.Completed:
			outcome = store.MeaningVectorPartitionVacuumRan
		case indexupkeep.Busy:
			outcome = store.MeaningVectorPartitionVacuumBusy
		case indexupkeep.Refused:
			outcome = store.MeaningVectorPartitionVacuumRefused
		case indexupkeep.GaveWay:
			outcome = store.MeaningVectorPartitionVacuumGaveWay
		}
		return store.MeaningVectorPartitionVacuumResult{Outcome: outcome, Guard: result.Guard, Reports: result.Reports, NextXID: result.NextXID}, nil
	}
}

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

	// meaningVectorHeldWarnAfter is how long after its oldest dirty row a partition still held
	// (store.MeaningVectorCleanHeld) is warned of, the owner repair's stall bound
	// (store.warnStalledMeaningVectorRepair). Before it a held partition is the expected state of
	// a pass that runs while transactions are in flight, logged at INFO, as a busy one is.
	meaningVectorHeldWarnAfter = 10 * time.Minute
)

// Log lines of the prewarm, which an operator greps for.
const (
	meaningVectorPrewarmStartLine       = "dispatch: prewarming meaning vector partitions"
	meaningVectorPrewarmDoneLine        = "dispatch: prewarmed meaning vector partitions; a search walks their graphs"
	meaningVectorPrewarmFailedLine      = "dispatch: prewarming a meaning vector partition failed; a search ranks its documents and comments as before until a later pass reads it"
	meaningVectorPrewarmUnavailableLine = "dispatch: meaning vector partitions cannot be prewarmed: pg_prewarm is not installed and this login may not create it; a search ranks documents and comments as before"
	meaningVectorPrewarmReadFailedLine  = "dispatch: reading the meaning vector graphs to prewarm failed"
	meaningVectorPrewarmStaleLine       = "dispatch: a prewarmed meaning vector partition changed or the server restarted while it was read; a later pass reads it again"
	meaningVectorCleanBusyLine          = "dispatch: a dirty meaning vector partition was not vacuumed: the index upkeep runs or owes another maintenance statement, or its VACUUM gave way; a later pass tries again"
	meaningVectorCleanRefusedLine       = "dispatch: a dirty meaning vector partition was not vacuumed: a guard of the index upkeep refused its VACUUM; a later pass tries again"
	meaningVectorNoUpkeepLine           = "dispatch: this process has no index upkeep, so no dirty meaning vector partition is vacuumed; each stays out of search"
	meaningVectorCleanHeldLine          = "dispatch: a dirty meaning vector partition is not clean yet: a transaction in flight when its dirty rows were read, or a snapshot that can still see the copies they cover, is open, so VACUUM's removable cutoff is not past them; a later pass tries again"
	meaningVectorCleanHeldLongLine      = "dispatch: a dirty meaning vector partition is still not clean 10 minutes after its oldest dirty row: VACUUM's removable cutoff has not passed its dirty rows, so a long transaction or snapshot is likely open; its project's documents and comments are ranked without the graph until a pass cleans it"
	meaningVectorCleanUnreadLine        = "dispatch: a dirty meaning vector partition's VACUUM report showed no removable cutoff for it, dead rows left on pages it could not lock, or the wraparound failsafe; a later pass tries again"
)

// RunMeaningVectorPrewarm prewarms meaning vector partitions at start, under
// meaningVectorPrewarmBound, and every meaningVectorPrewarmEvery after it, until ctx ends, and
// cleans each dirty one through vacuum (MeaningVectorUpkeepVacuum).
func RunMeaningVectorPrewarm(ctx context.Context, database *store.Store, residency *MeaningVectorResidency, vacuum store.MeaningVectorPartitionVacuum) {
	c := clock.Real()
	for ctx.Err() == nil {
		residency.Prewarm(ctx, database, vacuum, meaningVectorPrewarmBound)
		if c.Sleep(ctx, meaningVectorPrewarmEvery) != nil {
			return
		}
	}
}

// Prewarm is one pass of RunMeaningVectorPrewarm, bounded by bound. It reads the epoch of the
// server's current start (store.MeaningVectorResidencyEpoch) and then the graphs a search may
// walk, each with whether the database records it as read and no dirty row of its project stands
// (store.ReadMeaningVectorIndexes), and publishes the ones it does. It then reads into shared
// buffers, smallest first, each partition not resident, and, at most every
// meaningVectorRefreshEvery, each resident one after them: the partition and its graph
// (store.PrewarmMeaningVectorPartition), then every row a search with the arms reads beside it
// (prewarmMeaningVectorRows). A dirty partition, one whose project a write has hidden an owner of
// since a pass last cleaned it, waits until each repair the transactions of its dirty rows queued
// has swept the owner's copies, and the pass VACUUMs it first (store.CleanMeaningVectorPartition,
// the partition's VACUUM through vacuum, the index upkeep's), which removes the dead graph entries
// of the deleted copies (where vacuum is nil, every dirty partition stays out of search, which the
// pass logs once); the pass accepts it only where that
// VACUUM's removable cutoff is past every dirty row's transaction and the xmax the rows were read
// at. The cutoff is one horizon for the whole database, so the pass lets the clean wait for it
// (store.MeaningVectorCleanWait) until the first partition it finds held, and the rest of that
// pass's dirty partitions read it once and take no wait: one long transaction costs a pass one wait,
// not one for each dirty partition, and the partitions after them are still read. It records the
// partition under the epoch as soon as it is read, which
// records nothing where a crash or a restart since the pass began replaced the epoch or a rebuild
// replaced a file, deletes the dirty rows it read (store.ForgetMeaningVectorDirtyRows), and
// publishes it. A partition the bound or a failure leaves unread stays out of search until a later
// pass. The dirty partitions come after every other partition, and each clean runs under ctx, not
// the bound: a VACUUM over a large partition's graph can outlast the bound, and one cut off part way
// leaves the pass no report to read, so the next pass would VACUUM the partition again. The
// partition's read after its clean takes a bound of its own. Only one goroutine calls Prewarm at a
// time.
func (r *MeaningVectorResidency) Prewarm(ctx context.Context, database *store.Store, vacuum store.MeaningVectorPartitionVacuum, bound time.Duration) {
	run := ctx
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	epoch, err := database.MeaningVectorResidencyEpoch(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return
	}
	read, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, nil)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return
	}
	warm := map[string]struct{}{}
	var cold, again []store.MeaningVectorIndex
	var repairing []string
	refresh := time.Since(r.refreshed) >= meaningVectorRefreshEvery
	for _, index := range read {
		switch {
		case index.RepairsPending:
			repairing = append(repairing, index.Project)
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
	// The dirty partitions go last: their cleans run past the pass's bound (below), so every other
	// partition is read first.
	var todo, dirtyTodo []store.MeaningVectorIndex
	for _, index := range append(cold, again...) {
		if len(index.Dirty) > 0 {
			dirtyTodo = append(dirtyTodo, index)
		} else {
			todo = append(todo, index)
		}
	}
	todo = append(todo, dirtyTodo...)
	if len(todo) == 0 {
		return
	}
	var bytes int64
	for _, index := range todo {
		bytes += index.Bytes
	}
	started := time.Now()
	slog.Info(meaningVectorPrewarmStartLine, "partitions", len(todo), "cold", len(cold), "dirty", len(dirtyTodo),
		"repairing", repairing, "bytes", bytes, "bound", bound.String())
	var warmed, cleaned, left []string
	var blocks, windows int64
	wait := store.MeaningVectorCleanWait
	for _, index := range todo {
		at, cancelAt := ctx, context.CancelFunc(func() {})
		if len(index.Dirty) > 0 {
			if vacuum == nil {
				if !r.noUpkeep {
					slog.Warn(meaningVectorNoUpkeepLine, "partition", index.Table)
					r.noUpkeep = true
				}
				left = append(left, index.Project)
				continue
			}
			clean, ok := r.clean(run, database, index, wait, vacuum)
			if clean.Outcome == store.MeaningVectorCleanHeld {
				wait = 0
			}
			if !ok {
				left = append(left, index.Project)
				continue
			}
			cleaned = append(cleaned, index.Project)
			// The partition's read takes a bound of its own after its clean, which ran past the
			// pass's: a read cut short here would leave the clean's work for the next pass to redo.
			at, cancelAt = context.WithTimeout(run, bound)
		}
		n, rows, read, unavailable := r.read(at, database, index, epoch)
		cancelAt()
		if unavailable {
			return
		}
		if !read {
			left = append(left, index.Project)
			continue
		}
		blocks, windows = blocks+n, windows+rows
		warmed = append(warmed, index.Project)
		warm[index.Project] = struct{}{}
		r.publish(warm)
	}
	slog.Info(meaningVectorPrewarmDoneLine, "warmed", warmed, "vacuumed", cleaned, "cold", left, "blocks", blocks, "windows", windows,
		"took", time.Since(started).String(), "bound_passed", ctx.Err() != nil)
}

// clean runs index's clean (store.CleanMeaningVectorPartition), the partition's VACUUM through
// vacuum, under run, the pass's caller's context and not its bound, so a VACUUM of a large
// partition is never cut off part way, and logs any outcome but MeaningVectorCleaned, which it
// answers with ok.
func (r *MeaningVectorResidency) clean(run context.Context, database *store.Store, index store.MeaningVectorIndex, wait time.Duration, vacuum store.MeaningVectorPartitionVacuum) (store.MeaningVectorClean, bool) {
	clean, err := database.CleanMeaningVectorPartition(run, index, wait, vacuum)
	switch {
	case err != nil && run.Err() == nil:
		slog.Warn(meaningVectorPrewarmFailedLine, "partition", index.Table, "error", err)
	case err != nil:
	case clean.Outcome == store.MeaningVectorCleaned:
		return clean, true
	case clean.Outcome == store.MeaningVectorCleanBusy:
		slog.Info(meaningVectorCleanBusyLine, "partition", index.Table)
	case clean.Outcome == store.MeaningVectorCleanRefused:
		slog.Info(meaningVectorCleanRefusedLine, "partition", index.Table, "guard", clean.Guard)
	case clean.Outcome == store.MeaningVectorCleanHeld:
		line, log := meaningVectorCleanHeldLine, slog.Info
		if time.Since(index.DirtySince) > meaningVectorHeldWarnAfter {
			line, log = meaningVectorCleanHeldLongLine, slog.Warn
		}
		log(line, "partition", index.Table, "removable_cutoff", clean.Cutoff,
			"dirty_through", index.DirtyThrough, "snapshot_xmax", index.SnapshotXmax, "dirty_since", index.DirtySince)
	default:
		slog.Warn(meaningVectorCleanUnreadLine, "partition", index.Table)
	}
	return clean, false
}

// read reads index's partition and its graph into shared buffers, then every row a search with the
// arms reads beside it, records it under epoch, and deletes the dirty rows its read named, all
// under at. It answers the blocks and windows read and whether it recorded the partition, and
// unavailable where pg_prewarm is missing and cannot be made, which it logs once.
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
	if err == nil && recorded && len(index.Dirty) > 0 {
		err = database.ForgetMeaningVectorDirtyRows(at, index)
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
