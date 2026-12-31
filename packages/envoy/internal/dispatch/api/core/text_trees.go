package core

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func (s *Server) StoreDisplayTrees(ctx context.Context, subject string, texts ...string) {
	s.storeDisplayTreesIn(ctx, pmdoc.DisplayLatest, subject, texts...)
}

func (s *Server) StoreBodyDisplayTrees(ctx context.Context, subject string, bodies ...string) {
	s.storeDisplayTreesIn(ctx, pmdoc.DisplayBody, subject, bodies...)
}

func (s *Server) storeDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, subject string, texts ...string) {
	if len(texts) == 0 {
		return
	}
	s.storeTreesDetached(ctx, func(ctx context.Context, table texttrees.Table) error {
		return table.Store(ctx, mode, texts...)
	}, "subject", subject, "mode", int(mode))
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

func (s *Server) ReadDisplayTrees(ctx context.Context, trees bool) *texttrees.Reader {
	return s.readDisplayTreesIn(ctx, pmdoc.DisplayLatest, trees)
}

func (s *Server) readVersionDisplayTrees(ctx context.Context, trees bool) *texttrees.Reader {
	return s.readDisplayTreesIn(ctx, pmdoc.DisplayVersion, trees)
}

func (s *Server) readDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, trees bool) *texttrees.Reader {
	return texttrees.NewReader(ctx, mode, trees, s.Deps.Store, s.storeTreesDetached)
}

func (s *Server) storeTreesDetached(ctx context.Context, write func(context.Context, texttrees.Table) error, attrs ...any) {
	if !texttrees.Storable(ctx) {
		return
	}
	storing := poolguard.ForConcurrentWorker(DetachedFrom(ctx))
	table, hold := texttrees.For(s.Deps.Store), s.BeforeTreeStore
	s.Detached.Go(func() {
		if hold != nil {
			hold()
		}
		ctx, cancel := context.WithTimeout(storing, storeTreesTimeout)
		defer cancel()
		if err := write(ctx, table); err != nil {
			s.Log().Warn("dispatch: store display trees failed", append(slices.Clip(attrs), "error", err)...)
		}
	})
}

const storeTreesTimeout = 30 * time.Second

func (s *Server) StoreEventDisplayTrees(ctx context.Context, events []model.Event) {
	texts, first := eventDisplayTexts(events)
	if len(texts) == 0 {
		return
	}
	subject := events[first].Type + " " + strconv.FormatInt(events[first].ID, 10)
	s.storeTreesDetached(ctx, func(ctx context.Context, table texttrees.Table) error {
		return table.StoreModes(ctx, texts)
	}, "subject", subject)
}

func eventDisplayTexts(events []model.Event) (texts []texttrees.ModeText, first int) {
	var seen map[texttrees.ModeText]struct{}
	for index, event := range events {
		eventPayloadTexts(event, func(_, text string, mode pmdoc.DisplayMode) {
			entry := texttrees.ModeText{Mode: mode, Text: text}
			if _, repeated := seen[entry]; repeated {
				return
			}
			if seen == nil {
				seen = make(map[texttrees.ModeText]struct{}, 4)
				first = index
			}
			seen[entry] = struct{}{}
			texts = append(texts, entry)
		})
	}
	return texts, first
}
