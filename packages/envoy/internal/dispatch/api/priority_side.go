package api

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// priorityLevels is how many priority levels an issue can hold: 0 to 3 (parsePriorityFilter).
const priorityLevels = 4

// priorityShareReread is how long a server keeps what it read of the planner's statistics of
// issue_resolved's priorities before it reads them again (priorityShareRead.current). Postgres
// rewrites them only when it analyzes the table, which autovacuum does once enough of its rows
// changed, so they are as old as that analyze and the read adds at most this much.
const priorityShareReread = time.Minute

// prioritySide is the side of issue_resolved's stored rows that a stored read of priority= tests
// each issue against (prioritySideDrops).
type prioritySide int

const (
	// prioritySideOfStatistics is the server's own choice, by the planner's statistics.
	prioritySideOfStatistics prioritySide = iota
	// prioritySideKeep and prioritySideDrop, which only a test sets, hold every stored read of
	// priority= to priority_keys or to priority_drop.
	prioritySideKeep
	prioritySideDrop
)

// priorityShares are the shares of issue_resolved's rows that resolve no priority and that resolve
// each level, as the planner's statistics of the table give them. A level they do not list has no
// share.
type priorityShares struct {
	none   float64
	levels map[int16]float64
}

// priorityShareRead is what a server has read of those statistics: the shares, nil where Postgres
// holds none, and the moment, on the server's clock in nanoseconds, before which it reads them no
// more.
type priorityShareRead struct {
	shares   atomic.Pointer[priorityShares]
	rereadAt atomic.Int64
}

// current answers the shares read last, first reading them again through read where a
// priorityShareReread has passed since the last read, on c. One request at a time reads them, and
// the others answer the shares read before. A read that fails keeps those and logs a warning
// unless the request has ended.
func (r *priorityShareRead) current(ctx context.Context, c clock.Clock, read func(context.Context) (*priorityShares, error)) *priorityShares {
	now := c.Now().UnixNano()
	if at := r.rereadAt.Load(); now >= at && r.rereadAt.CompareAndSwap(at, now+int64(priorityShareReread)) {
		shares, err := read(ctx)
		switch {
		case err == nil:
			r.shares.Store(shares)
		case ctx.Err() == nil:
			slog.Warn("dispatch: read the planner's statistics of issue_resolved's priorities; a stored priority= read keeps the side it read before", "error", err)
		}
	}
	return r.shares.Load()
}

// prioritySideDrops answers whether a stored read of priority= that names levels, and none where
// none is set, tests each issue against priority_drop rather than priority_keys
// (priorityStoredSideV2): whether the set keeps more of issue_resolved's rows than it drops. Both
// sides keep the same issues; the statement hashes the side's rows and probes each issue it scans
// against them, so the smaller side costs less. A set of every level and none drops nothing, which
// the request alone says. Any other set takes its side from the shares the planner's statistics
// give (readPriorityShares), read at most once a priorityShareReread, so no request sends a
// statement over the stored rows to choose; where Postgres holds no statistics of the table, the
// read keeps priority_keys.
func (s *server) prioritySideDrops(ctx context.Context, levels []int16, none bool) bool {
	switch s.prioritySide {
	case prioritySideKeep:
		return false
	case prioritySideDrop:
		return true
	}
	named := map[int16]bool{}
	for _, level := range levels {
		named[level] = true
	}
	if none && len(named) == priorityLevels {
		return true
	}
	shares := s.priorityShares.current(ctx, s.clock(), s.readPriorityShares)
	if shares == nil {
		return false
	}
	kept := 0.0
	if none {
		kept += shares.none
	}
	for level := range named {
		kept += shares.levels[level]
	}
	return kept > 0.5
}

// readPriorityShares reads the planner's statistics of issue_resolved's priority column (pg_stats):
// the share of its rows that hold none (null_frac), and of those at each level its most common
// values list (most_common_vals beside most_common_freqs), which for a column of a few values
// lists each value its analyze sampled more than once. It answers nil where the table has not been
// analyzed.
func (s *server) readPriorityShares(ctx context.Context) (*priorityShares, error) {
	var none float32
	var values []int16
	var freqs []float32
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select null_frac, coalesce(most_common_vals::text::smallint[], '{}'), coalesce(most_common_freqs, '{}')
		from pg_stats
		where schemaname = 'public' and tablename = 'issue_resolved' and attname = 'priority' and not inherited`).Scan(&none, &values, &freqs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	shares := &priorityShares{none: float64(none), levels: make(map[int16]float64, len(values))}
	for index, value := range values {
		if index < len(freqs) {
			shares.levels[value] = float64(freqs[index])
		}
	}
	return shares, nil
}
