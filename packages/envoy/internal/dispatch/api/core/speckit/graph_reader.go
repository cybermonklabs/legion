package speckit

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StoreViewerOf is viewer for a statement under the row policies. HeldTo stays empty, since model.Viewer does not carry the one
// project that a credential writes to: whoever lets the statement write fills it in, as OnRequestPool does.
func StoreViewerOf(viewer model.Viewer) store.Viewer {
	return store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open}
}

func SnapshotViewerOf(ctx context.Context, q store.Queryer) (context.Context, model.Viewer, error) {
	return snapshotViewerBy(ctx, func(caller model.Actor) (model.Viewer, error) {
		read, err := access.Resolve(asof.WithoutCut(ctx), q, caller)
		if err == nil {
			access.KeepReader(ctx, read)
		}
		return read, err
	})
}

func WithSnapshotViewer(ctx context.Context, read model.Viewer) (context.Context, model.Viewer, error) {
	return snapshotViewerBy(ctx, func(model.Actor) (model.Viewer, error) { return read, nil })
}

func snapshotViewerBy(ctx context.Context, resolve func(caller model.Actor) (model.Viewer, error)) (context.Context, model.Viewer, error) {
	lazy, ok := ctx.Value(sightkit.RequestViewerKey{}).(*sightkit.LazyViewer)
	if !ok {
		return ctx, model.Viewer{}, ErrNoRequestViewer
	}
	if lazy.Read.Load() && lazy.Err != nil {
		return ctx, model.Viewer{}, lazy.Err
	}
	if lazy.Held {
		return ctx, lazy.Viewer, nil
	}
	read, err := resolve(lazy.Caller)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	next := &sightkit.LazyViewer{Caller: lazy.Caller, Viewer: read}
	if listed := lazy.Listed.Load(); listed != nil {
		sightkit.HoldListed(next, lazy.Caller.Credential, read, *listed)
	}
	return withReadViewer(ctx, next), read, nil
}

var ErrNoRequestViewer = errors.New("api: the caller's projects were read on a request that carries none")

var errViewerCallerMismatch = errors.New("api: the caller's projects were read on a request that carries another caller's")

func WithRequestViewer(ctx context.Context, caller model.Actor) context.Context {
	if carried, ok := ctx.Value(sightkit.RequestViewerKey{}).(*sightkit.LazyViewer); ok {
		if access.ResolvesAlike(carried.Caller, caller) {
			return ctx
		}
		return withReadViewer(ctx, &sightkit.LazyViewer{Caller: caller, Err: errViewerCallerMismatch})
	}
	return context.WithValue(ctx, sightkit.RequestViewerKey{}, &sightkit.LazyViewer{Caller: caller})
}

func WithHeldViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return withReadViewer(ctx, &sightkit.LazyViewer{Viewer: viewer, Held: true})
}

func withReadViewer(ctx context.Context, held *sightkit.LazyViewer) context.Context {
	held.Once.Do(func() { held.Read.Store(true) })
	return context.WithValue(ctx, sightkit.RequestViewerKey{}, held)
}

func RequestWithViewer(r *http.Request, caller model.Actor) *http.Request {
	if ctx := WithRequestViewer(r.Context(), caller); ctx != r.Context() {
		return r.WithContext(ctx)
	}
	return r
}

var EveryReader = model.Actor{}
