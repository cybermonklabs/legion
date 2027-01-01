package issues

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const priorityLevels = 4

func (s *Server) prioritySideDrops(ctx context.Context, levels []int16, none bool) bool {
	return s.Hooks.AroundPrioritySide(s.statisticsDropSide)(ctx, levels, none)
}

func (s *Server) statisticsDropSide(ctx context.Context, levels []int16, none bool) bool {
	named := map[int16]bool{}
	for _, level := range levels {
		named[level] = true
	}
	if none && len(named) == priorityLevels {
		return true
	}
	shares := s.PriorityShares.Current(ctx, s.Clock(), s.readPriorityShares)
	if shares == nil {
		return false
	}
	kept := 0.0
	if none {
		kept += shares.None
	}
	for level := range named {
		kept += shares.Levels[level]
	}
	return kept > 0.5
}

func (s *Server) readPriorityShares(ctx context.Context) (*core.PriorityShares, error) {
	var none float32
	var values []int16
	var freqs []float32
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select null_frac, coalesce(most_common_vals::text::smallint[], '{}'), coalesce(most_common_freqs, '{}')
		from pg_stats
		where schemaname = 'public' and tablename = 'issue_resolved' and attname = 'priority' and not inherited`).Scan(&none, &values, &freqs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	shares := &core.PriorityShares{None: float64(none), Levels: make(map[int16]float64, len(values))}
	for index, value := range values {
		if index < len(freqs) {
			shares.Levels[value] = float64(freqs[index])
		}
	}
	return shares, nil
}
