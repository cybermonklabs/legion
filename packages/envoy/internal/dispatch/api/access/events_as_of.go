package access

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// EventLogEnd is the largest id that a page of the whole log may hold, now or at the cut of ctx: an
// event whose write is still open holds back each one after it.
func (s *Server) EventLogEnd(ctx context.Context) (int64, error) {
	through, _, err := s.SinceHorizon(asof.WithoutCut(ctx), core.ReferencesSinceWait)
	if err != nil {
		return 0, err
	}
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return through, nil
	}
	newest, err := s.newestEventIDAtTheCut(ctx)
	if err != nil {
		return 0, err
	}
	return min(through, newest), nil
}

func (s *Server) newestEventIDAtTheCut(ctx context.Context) (int64, error) {
	var newest *int64
	if err := s.Deps.Store.Pool.QueryRow(ctx, asof.NewestEventIDStatement).Scan(&newest); err != nil {
		return 0, fmt.Errorf("read the newest event id at the cut: %w", err)
	}
	if newest == nil {
		return 0, nil
	}
	return *newest, nil
}
