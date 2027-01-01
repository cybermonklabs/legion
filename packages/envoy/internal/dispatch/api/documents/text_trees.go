package documents

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func (s *Server) readVersionDisplayTrees(ctx context.Context, trees bool) *texttrees.Reader {
	return s.ReadDisplayTreesIn(ctx, pmdoc.DisplayVersion, trees)
}
