package conversationkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func (s *Server) StoreBodyDisplayTrees(ctx context.Context, subject string, bodies ...string) {
	s.StoreDisplayTreesIn(ctx, pmdoc.DisplayBody, subject, bodies...)
}

func (s *Server) StoreDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, subject string, texts ...string) {
	if len(texts) == 0 {
		return
	}
	s.StoreTreesDetached(ctx, func(ctx context.Context, table texttrees.Table) error {
		return table.Store(ctx, mode, texts...)
	}, "subject", subject, "mode", int(mode))
}
