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

// unreadProject checks the node's project. A node with no project passes for an open viewer or
// the server. Reference reads check access to the owning file separately.
func unreadProject(viewer model.Viewer, project string) bool {
	if project == "" {
		return !viewer.Open && !viewer.All
	}
	return !viewerReads(viewer, project)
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
	return access.Resolve(asof.WithoutCut(ctx), s.deps.Store.Pool, caller)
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
}

var errNoRequestViewer = errors.New("api: the caller's projects were read on a request that carries none")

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

// readerViewing is who carrying the projects caller reads now (model.Actor.Viewer), read once for r
// (withRequestViewer, requestViewer): the reader a read that counts the reference graph counts for
// (countReads), so that no count it answers holds an edge of a project the caller does not read.
// caller is r's caller as the route already resolved it (optionalActor, resolveCaller), its
// credential kept, so the read looks its caller up once a request rather than again for its
// counts. It is read before the read's own transaction opens, since a pool read inside one is
// refused (poolguard.ErrNestedAcquire). A read at a past time counts nothing (readIssueParts,
// queueAskDetails), so it reads no projects for one and answers who as it stands.
func (s *server) readerViewing(r *http.Request, caller, who model.Actor) (model.Actor, error) {
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		return who, nil
	}
	viewer, err := s.requestViewer(withRequestViewer(r.Context(), caller))
	if err != nil {
		return who, err
	}
	who.Viewer = &viewer
	return who, nil
}

// countingReader is the request's caller, resolved once (resolveCaller), as the reader of a read
// whose answer counts the reference graph for it (readerViewing), with the request that carries
// that caller. A caller that does not resolve, or whose projects cannot be read, is answered
// here, and false.
func (s *server) countingReader(w http.ResponseWriter, r *http.Request) (model.Actor, *http.Request, bool) {
	caller, resolved, ok := s.resolveCaller(w, r)
	if !ok {
		return model.Actor{}, r, false
	}
	who, err := s.readerViewing(resolved, caller, caller.Recorded())
	if err != nil {
		s.writeHandlerError(w, resolved, err)
		return model.Actor{}, resolved, false
	}
	return who, resolved, true
}

func (s *server) requestReader(r *http.Request) model.Actor {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}
	}
	return actor
}

var everyReader = model.Actor{}
