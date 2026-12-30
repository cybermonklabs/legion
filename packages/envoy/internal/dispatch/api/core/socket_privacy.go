package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func socketReaderContext(ctx context.Context, reader model.Actor) context.Context {
	ctx = model.WithSocketReader(ctx, reader)
	if reader.Viewer == nil {
		return ctx
	}
	viewer := *reader.Viewer
	ctx = withReadViewer(ctx, &LazyViewer{Caller: reader, Viewer: viewer})
	return store.WithViewer(ctx, store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
}
