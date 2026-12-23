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
	actor, _, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	return actor, true
}

func (s *server) actingViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	actor, _, ok := s.admittedCaller(w, r)
	if !ok {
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
// answers false. The caller is the one the route's caller gate admitted (admittedCaller), whose
// projects are the request's (requestViewer, read through access.Resolve where no layer outside
// read them): a personal token or a broker token is held to what it reads, never to what its person
// reads at a browser. A path that resolves to no project - a file of an agent's conversation, which
// no project owns, or a document, an issue or a project that no row holds - is the handler's to
// answer, as it always was, and reads no projects here. resolve reads the rows as they stand now
// (asof.WithoutCut), since nothing moves a document between projects, and the viewer is today's
// (viewerOf). A failed read of the project is a 500. Once the path resolves to a project, the
// request it answers and the one it hands hidden carry that caller's projects (withRequestViewer),
// the read the sight gate in front of it made, so the handler resolves neither again.
// withinSeenDocument asks it for a route the sight gate admits every full member to whose path
// names one document: a person's read state of a document and a mark of one.
func (s *server) readsDocumentProjectOf(w http.ResponseWriter, r *http.Request, resolve projectResolver, hidden http.HandlerFunc) (*http.Request, bool) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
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
	caller, _, ok := admittedCallerOf(r)
	if !ok {
		return model.Viewer{}, errNoAdmittedCaller
	}
	return s.viewerAt(r.Context(), caller)
}

// requestCredentialArgument is the credential argument of the caller the route's caller gate
// admitted (access.CredentialArgument), and the server's own fault for a request that carries
// none (errNoAdmittedCaller).
func (s *server) requestCredentialArgument(r *http.Request) ([]byte, error) {
	caller, _, ok := admittedCallerOf(r)
	if !ok {
		return nil, errNoAdmittedCaller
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

func (s *server) requestReader(r *http.Request) model.Actor {
	actor, _, _ := admittedCallerOf(r)
	return actor
}

var everyReader = model.Actor{}
