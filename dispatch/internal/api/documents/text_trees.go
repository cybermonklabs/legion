package documents

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

func (s *Server) readVersionDisplayTrees(ctx context.Context, trees bool) *texttrees.Reader {
	return s.ReadDisplayTreesIn(ctx, pmdoc.DisplayVersion, trees)
}
