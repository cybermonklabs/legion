package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

var errSearchWithoutViewer = errors.New("search: caller's viewer was not resolved")

func requireSearchViewer(viewer model.Viewer) error {
	if viewer.Open == viewer.Restricted {
		return errSearchWithoutViewer
	}
	return nil
}

func (s *server) actingReader(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	return actor, true
}

func (s *server) actingViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	viewer, err := s.viewerAt(r.Context(), actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	return actor, viewer, true
}

func (s *server) readsProjectOf(w http.ResponseWriter, r *http.Request, resolve projectResolver, missing error) bool {
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return false
	}
	project, _, err := resolve(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return false
	}
	if project == "" || !viewerReads(viewer, project) {
		s.writeHandlerError(w, r, missing)
		return false
	}
	return true
}

// now, it hands the request to hidden, the answer of a hidden document (withinSeenDocument), and
// again. withinSeenDocument asks it for a route the sight gate admits every full member to whose
func (s *server) readsDocumentProjectOf(w http.ResponseWriter, r *http.Request, resolve projectResolver, hidden http.HandlerFunc) (*http.Request, bool) {
	r = s.withResolvedCaller(r)
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return r, false
	}
	project, _, err := resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return r, false
	}
	if project == "" {
		return r, true
	}
	r = requestWithViewer(r, caller)
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return r, false
	}
	if !viewerReads(viewer, project) {
		hidden(w, r)
		return r, false
	}
	return r, true
}

func viewerReads(viewer model.Viewer, project string) bool {
	return viewer.All || slices.Contains(viewer.Sees, project)
}

func (s *server) callerViewer(r *http.Request) (model.Viewer, error) {
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return model.Viewer{}, err
	}
	return s.viewerAt(r.Context(), caller)
}

func (s *server) requestCredentialArgument(r *http.Request) ([]byte, error) {
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return nil, err
	}
	return access.CredentialArgument(caller)
}

func (s *server) viewerOf(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return access.Resolve(asof.WithoutCut(ctx), s.deps.System.Pool, caller)
}

func (s *server) viewerAt(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return s.requestViewer(withRequestViewer(ctx, caller))
}

func snapshotViewerOf(ctx context.Context, q store.Queryer) (context.Context, model.Viewer, error) {
	lazy, ok := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !ok {
		return ctx, model.Viewer{}, errNoRequestViewer
	}
	if lazy.read.Load() && lazy.err != nil {
		return ctx, model.Viewer{}, lazy.err
	}
	if lazy.held {
		return ctx, lazy.viewer, nil
	}
	read, err := access.Resolve(asof.WithoutCut(ctx), q, lazy.caller)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	next := &lazyViewer{caller: lazy.caller, viewer: read}
	if listed := lazy.listed.Load(); listed != nil {
		holdListed(next, read, *listed)
	}
	return withReadViewer(ctx, next), read, nil
}

type requestViewerKey struct{}

type lazyViewer struct {
	caller model.Actor
	held   bool
	once   sync.Once
	read   atomic.Bool
	viewer model.Viewer
	err    error
	hold   atomic.Pointer[model.Viewer]
	listed atomic.Pointer[string]

	prepared, preparedHold atomic.Pointer[store.PreparedViewer]
}

func (v *lazyViewer) forStore() (*store.PreparedViewer, error) {
	viewer, kept := &v.viewer, &v.prepared
	if hold := v.hold.Load(); hold != nil {
		viewer, kept = hold, &v.preparedHold
	}
	if prepared := kept.Load(); prepared != nil {
		return prepared, nil
	}
	if viewer.All {
		return nil, errServerViewerOnRequest
	}
	prepared, err := store.Prepare(store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	if err == nil {
		kept.Store(prepared)
	}
	return prepared, err
}

var errNoRequestViewer = errors.New("api: the caller's projects were read on a request that carries none")

var errServerViewerOnRequest = errors.New("api: a statement of the server's own viewer was sent on the request store: send it on the system store")

var errViewerCallerMismatch = errors.New("api: the caller's projects were read on a request that carries another caller's")

func withRequestViewer(ctx context.Context, caller model.Actor) context.Context {
	if carried, ok := ctx.Value(requestViewerKey{}).(*lazyViewer); ok {
		if access.ResolvesAlike(carried.caller, caller) {
			return ctx
		}
		return withReadViewer(ctx, &lazyViewer{caller: caller, err: errViewerCallerMismatch})
	}
	return context.WithValue(ctx, requestViewerKey{}, &lazyViewer{caller: caller})
}

func withHeldViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return withReadViewer(ctx, &lazyViewer{viewer: viewer, held: true})
}

func withReadViewer(ctx context.Context, held *lazyViewer) context.Context {
	held.once.Do(func() { held.read.Store(true) })
	return context.WithValue(ctx, requestViewerKey{}, held)
}

func requestWithViewer(r *http.Request, caller model.Actor) *http.Request {
	if ctx := withRequestViewer(r.Context(), caller); ctx != r.Context() {
		return r.WithContext(ctx)
	}
	return r
}

func (s *server) requestViewer(ctx context.Context) (model.Viewer, error) {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried {
		return model.Viewer{}, errNoRequestViewer
	}
	lazy.once.Do(func() {
		lazy.viewer, lazy.err = s.viewerOf(ctx, lazy.caller)
		lazy.read.Store(true)
	})
	return lazy.viewer, lazy.err
}

func (s *server) storeViewer(ctx context.Context) (*store.PreparedViewer, error) {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried {
		return noViewer, nil
	}
	if _, err := s.requestViewer(ctx); err != nil {
		return nil, err
	}
	return lazy.forStore()
}

var noViewer, _ = store.Prepare(store.Viewer{})

func (s *server) requestContext(ctx context.Context) context.Context {
	return store.WithViewerSource(poolguard.WithTransactionTracking(ctx), s.storeViewer)
}

func (s *server) viewRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); !decided {
			r = s.withResolvedCaller(r)
		}
		if caller, _, err := s.optionalActor(r); err == nil && caller.Credential != nil {
			r = requestWithViewer(r, caller)
		}
		next(w, r)
	}
}

func (s *server) requestReader(r *http.Request) model.Actor {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}
	}
	return actor
}

var everyReader = model.Actor{}
