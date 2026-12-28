package api

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const priorityLevels = 4

const priorityShareReread = time.Minute

type prioritySide int

const (
	prioritySideOfStatistics prioritySide = iota
	prioritySideKeep
	prioritySideDrop
)

type priorityShares struct {
	none   float64
	levels map[int16]float64
}

type priorityShareRead struct {
	shares   atomic.Pointer[priorityShares]
	rereadAt atomic.Int64
}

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

// readPriorityShares reads as the server: pg_stats answers no row of a table whose row security is
// active for the role that asks. One read serves every caller, since the shares only choose between
// two texts that answer alike, and no answer holds them.
func (s *server) readPriorityShares(ctx context.Context) (*priorityShares, error) {
	var none float32
	var values []int16
	var freqs []float32
	err := s.deps.System.Pool.QueryRow(ctx, `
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
