package core

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func (s *Server) ReadDisplayTrees(ctx context.Context, trees bool) *texttrees.Reader {
	return s.ReadDisplayTreesIn(ctx, pmdoc.DisplayLatest, trees)
}

func (s *Server) ReadDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, trees bool) *texttrees.Reader {
	return texttrees.NewReader(ctx, mode, trees, s.Deps.Store, s.StoreTreesDetached)
}

func (s *Server) StoreTreesDetached(ctx context.Context, write func(context.Context, texttrees.Table) error, attrs ...any) {
	if !texttrees.Storable(ctx) {
		return
	}
	storing := poolguard.ForConcurrentWorker(DetachedFrom(ctx))
	table, hold := texttrees.For(s.Deps.Store), s.Hooks.BeforeTreeStoreForAPI()
	s.GoDetached(ctx, func() {
		hold()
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
	s.StoreTreesDetached(ctx, func(ctx context.Context, table texttrees.Table) error {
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
