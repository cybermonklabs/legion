package access

import (
	"context"

	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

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
