package graphkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func (s *Server) StoreDisplayTrees(ctx context.Context, subject string, texts ...string) {
	conversationkit.Of(s.Server).StoreDisplayTreesIn(ctx, pmdoc.DisplayLatest, subject, texts...)
}

type TextVisit func(tree *displaymodel.DisplayTree, text string)

func VisitTreeText(visit TextVisit, tree *displaymodel.DisplayTree, text string) {
	if text != "" {
		visit(tree, text)
	}
}

func VisitTreeTextOf(visit TextVisit, tree *displaymodel.DisplayTree, text *string) {
	if text != nil {
		VisitTreeText(visit, tree, *text)
	}
}

func WalkedTexts(walk func(TextVisit)) []string {
	var texts []string
	walk(func(_ *displaymodel.DisplayTree, text string) { texts = append(texts, text) })
	return texts
}
