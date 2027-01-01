package documents

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) readVersionDisplayTrees(ctx context.Context, trees bool) *texttrees.Reader {
	return s.ReadDisplayTreesIn(ctx, pmdoc.DisplayVersion, trees)
}
