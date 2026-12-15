package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MeaningVectorResidency is which project partitions of meaning_vectors this process has read
// into the database's shared buffers, by their graph's OID and the server start they were read
// in. A search walks a project's graph only where this holds it warm and the catalog, read in the
// search's own transaction, still names that graph under that start (meaningVectorProjects). A
// fully cold walk of the largest partition took 59 s on a production-shaped copy, four times the
// statement's bound, so a partition this process has not prewarmed keeps the meaning half it had
// before the arm: its documents and comments are ranked by their keyword arms and by the meaning
// of their own windows (searchOwnWindowLegs).
//
// The zero value holds nothing warm. A nil residency is a server with no arm (Deps.MeaningVectors).
type MeaningVectorResidency struct {
	warm atomic.Pointer[meaningVectorsWarm]
	// refreshed is when the last pass read every warm partition again, and unavailable that a pass
	// found pg_prewarm missing and not creatable, which it logs once. Only Prewarm's one goroutine
	// reads or writes them.
	refreshed   time.Time
	unavailable bool
}

// meaningVectorsWarm is one published state: the server start the graphs were read in, and the
// OID of each project's graph read.
type meaningVectorsWarm struct {
	serverStarted time.Time
	graphs        map[string]uint32
}

// NewMeaningVectorResidency is a residency that holds no partition warm.
func NewMeaningVectorResidency() *MeaningVectorResidency { return &MeaningVectorResidency{} }

// Warm is the projects whose partitions this process holds warm, sorted.
func (r *MeaningVectorResidency) Warm() []string {
	if r == nil {
		return nil
	}
	warm := r.warm.Load()
	if warm == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(warm.graphs))
}

const (
	// meaningVectorPrewarmEvery is how often RunMeaningVectorPrewarm reads the catalog for a graph
	// built, rebuilt or dropped and a server restart since its last pass, the index build's own
	// cadence (RunMeaningVectorIndexBuild).
	meaningVectorPrewarmEvery = time.Minute
	// meaningVectorRefreshEvery is how often a pass reads every warm partition again, which puts
	// back any page evicted since and marks each page used. A read of a page in shared buffers is
	// a hit, so a warm partition costs a pass CPU and no I/O.
	meaningVectorRefreshEvery = 10 * time.Minute
	// meaningVectorPrewarmBound bounds one pass, the startup pass among them: a partition the pass
	// has not read by then stays cold until a later pass reads it. At an extrapolated 31.6 GB of
	// partitions for production's estimated 4.25 million windows and a disk read of about 200 MB/s,
	// the startup pass takes under three minutes.
	meaningVectorPrewarmBound = 10 * time.Minute
)

// Log lines of the prewarm, which an operator greps for.
const (
	meaningVectorPrewarmStartLine       = "dispatch: prewarming meaning vector partitions"
	meaningVectorPrewarmDoneLine        = "dispatch: prewarmed meaning vector partitions; a search walks their graphs"
	meaningVectorPrewarmFailedLine      = "dispatch: prewarming a meaning vector partition failed; a search ranks its documents and comments as before until a later pass reads it"
	meaningVectorPrewarmUnavailableLine = "dispatch: meaning vector partitions cannot be prewarmed: pg_prewarm is not installed and this login may not create it; a search ranks documents and comments as before"
	meaningVectorPrewarmReadFailedLine  = "dispatch: reading the meaning vector graphs to prewarm failed"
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

// Prewarm is one pass of RunMeaningVectorPrewarm, bounded by bound. It reads the graphs a search
// may walk (store.ReadMeaningVectorIndexes) and at once stops holding warm each partition whose
// graph is gone or rebuilt, and every partition where the server restarted since it was read. It
// then reads each partition not held warm into shared buffers, smallest first: the partition and
// its graph (store.PrewarmMeaningVectorPartition), then every row a walk of it reads beside it
// (prewarmMeaningVectorRows). It holds the partition warm as soon as both are read; at most every
// meaningVectorRefreshEvery it reads the warm ones again too. A partition the bound or a failure
// leaves unread stays cold until a later pass. Only one goroutine calls Prewarm at a time.
func (r *MeaningVectorResidency) Prewarm(ctx context.Context, database *store.Store, bound time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	read, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, nil)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(meaningVectorPrewarmReadFailedLine, "error", err)
		}
		return
	}
	previous := r.warm.Load()
	kept := map[string]uint32{}
	if previous != nil && previous.serverStarted.Equal(read.ServerStarted) {
		for _, graph := range read.Indexes {
			if oid, ok := previous.graphs[graph.Project]; ok && oid == graph.OID {
				kept[graph.Project] = oid
			}
		}
	}
	r.publish(read.ServerStarted, kept)
	refresh := time.Since(r.refreshed) >= meaningVectorRefreshEvery
	var todo []store.MeaningVectorIndex
	var bytes int64
	for _, graph := range read.Indexes {
		if _, warm := kept[graph.Project]; warm && !refresh {
			continue
		}
		todo = append(todo, graph)
		bytes += graph.Bytes
	}
	if len(todo) == 0 {
		return
	}
	started := time.Now()
	slog.Info(meaningVectorPrewarmStartLine, "partitions", len(todo), "bytes", bytes, "bound", bound.String())
	var warmed, cold []string
	var blocks, windows int64
	for _, graph := range todo {
		n, err := database.PrewarmMeaningVectorPartition(ctx, graph)
		switch {
		case errors.Is(err, store.ErrMeaningVectorPrewarmUnavailable):
			if !r.unavailable {
				slog.Warn(meaningVectorPrewarmUnavailableLine, "error", err)
				r.unavailable = true
			}
			return
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn(meaningVectorPrewarmFailedLine, "partition", graph.Table, "error", err)
			}
			cold = append(cold, graph.Project)
			continue
		}
		rows, err := prewarmMeaningVectorRows(ctx, database, graph.Project)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn(meaningVectorPrewarmFailedLine, "partition", graph.Table, "error", err)
			}
			cold = append(cold, graph.Project)
			continue
		}
		blocks += n
		windows += rows
		warmed = append(warmed, graph.Project)
		kept[graph.Project] = graph.OID
		r.publish(read.ServerStarted, kept)
	}
	if refresh && len(cold) == 0 {
		r.refreshed = time.Now()
	}
	slog.Info(meaningVectorPrewarmDoneLine, "warmed", warmed, "cold", cold, "blocks", blocks, "windows", windows,
		"took", time.Since(started).String(), "bound_passed", ctx.Err() != nil)
}

// prewarmMeaningVectorRows reads every row a walk of project's partition reads beside the
// partition (meaningVectorRowsSQL) into shared buffers, and answers the windows it read them for.
// A walk reads one owner, its issue and document, the owner's graph_nodes row and the window's
// source embeddings row for each window it visits; a graph prewarmed without them left the first
// search after a restart reading them from disk, up to 17.7 s on a production-shaped copy, past
// the statement's bound. The read runs with hash and merge joins off, so each row is reached by
// the index probe a walk makes, and with no credential, so a node reserved for its author is read
// and not admitted, as a walk reads it.
func prewarmMeaningVectorRows(ctx context.Context, database *store.Store, project string) (int64, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("prewarm the rows of meaning vector partition of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range []string{"set local enable_hashjoin = off", "set local enable_mergejoin = off", "set local statement_timeout = 0"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return 0, fmt.Errorf("prewarm the rows of meaning vector partition of %s: %w", project, err)
		}
	}
	var windows int64
	if err := tx.QueryRow(ctx, meaningVectorRowsSQL(), project, refs.VisibilityArg(model.Actor{})).Scan(&windows); err != nil {
		return 0, fmt.Errorf("prewarm the rows of meaning vector partition of %s: %w", project, err)
	}
	return windows, nil
}

// publish stores a copy of graphs read under serverStarted as the warm state searches read.
func (r *MeaningVectorResidency) publish(serverStarted time.Time, graphs map[string]uint32) {
	r.warm.Store(&meaningVectorsWarm{serverStarted: serverStarted, graphs: maps.Clone(graphs)})
}
