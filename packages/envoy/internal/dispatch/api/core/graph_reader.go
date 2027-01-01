package core

import (
	"context"
	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) ActingReader(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	return actor, true
}

func (s *Server) ActingViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, model.Viewer{}, false
	}
	viewer, err := s.ViewerAt(r.Context(), actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	return actor, viewer, true
}

func (s *Server) CallerViewer(r *http.Request) (model.Viewer, error) {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Viewer{}, ErrNoAdmittedCaller
	}
	return s.ViewerAt(r.Context(), caller)
}

func (s *Server) ViewerOf(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return access.Resolve(asof.WithoutCut(ctx), s.Database(), caller)
}

func (s *Server) ViewerAt(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return s.RequestViewer(WithRequestViewer(ctx, caller))
}

func (s *Server) GraphReader(ctx context.Context, caller model.Actor) (model.Actor, error) {
	ctx = WithRequestViewer(ctx, caller)
	if _, err := s.RequestViewer(ctx); err != nil {
		return model.Actor{}, err
	}
	viewer, _ := ViewerFrom(ctx)
	caller.Viewer = &viewer
	return caller, nil
}

// StoreViewerOf is viewer for a read under the row policies, and for no write: HeldTo stays empty, since model.Viewer does not
// carry the one project that a credential writes to.
func StoreViewerOf(viewer model.Viewer) store.Viewer {
	return store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open}
}

// SnapshotViewerOf reads in q what the caller of a request may see, and returns it with a context that
// carries it for the reads that follow in q. A list over several projects calls it in the transaction that
// reads its rows, so that the rows and the right to see them are of one moment:
//
//	query := core.V2Query[votesQuery](r)
//	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
//		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
//		if err != nil {
//			return err
//		}
//		if query.Issue != "" {
//			named := core.StepPath{"key": query.Issue}
//			found, sees, err := core.ReadCallerRow(ctx, tx, routing.ProjectPathIssue, named, viewer)
//			if err != nil {
//				return err
//			}
//			if !found || !sees {
//				return core.IssueNotFoundV2(query.Issue)
//			}
//		}
//		rows, err := tx.Query(ctx, `select v.id, v.issue from votes v
//			where `+access.ProjectClause("v.project_key", "$1")+` and ($2 = '' or v.issue = $2)
//			order by v.created_at desc, v.id`,
//			access.VisibilityArgument(viewer), query.Issue)
//
// The filter for one issue answers 404 in the same words for an issue that does not exist and for one that
// the caller may not see. A filter that takes several issues leaves both out, since no row of them comes back.
//
// A list that can grow takes its pages from package platform/keyset.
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
	lazy, ok := ctx.Value(RequestViewerKey{}).(*LazyViewer)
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
	next := &LazyViewer{Caller: lazy.Caller, Viewer: read}
	if listed := lazy.Listed.Load(); listed != nil {
		HoldListed(next, lazy.Caller.Credential, read, *listed)
	}
	return withReadViewer(ctx, next), read, nil
}

var ErrNoRequestViewer = errors.New("api: the caller's projects were read on a request that carries none")

var errViewerCallerMismatch = errors.New("api: the caller's projects were read on a request that carries another caller's")

func WithRequestViewer(ctx context.Context, caller model.Actor) context.Context {
	if carried, ok := ctx.Value(RequestViewerKey{}).(*LazyViewer); ok {
		if access.ResolvesAlike(carried.Caller, caller) {
			return ctx
		}
		return withReadViewer(ctx, &LazyViewer{Caller: caller, Err: errViewerCallerMismatch})
	}
	return context.WithValue(ctx, RequestViewerKey{}, &LazyViewer{Caller: caller})
}

func WithHeldViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return withReadViewer(ctx, &LazyViewer{Viewer: viewer, Held: true})
}

func withReadViewer(ctx context.Context, held *LazyViewer) context.Context {
	held.Once.Do(func() { held.Read.Store(true) })
	return context.WithValue(ctx, RequestViewerKey{}, held)
}

func RequestWithViewer(r *http.Request, caller model.Actor) *http.Request {
	if ctx := WithRequestViewer(r.Context(), caller); ctx != r.Context() {
		return r.WithContext(ctx)
	}
	return r
}

func (s *Server) RequestViewer(ctx context.Context) (model.Viewer, error) {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if !carried {
		return model.Viewer{}, ErrNoRequestViewer
	}
	lazy.Once.Do(func() {
		lazy.Epoch = s.SocketAccess.Epoch()
		lazy.Viewer, lazy.Err = s.ViewerOf(ctx, lazy.Caller)
		lazy.Read.Store(true)
	})
	return lazy.Viewer, lazy.Err
}

// ViewerAfterWait is ctx's caller with their projects read again, and the context that carries them, for an answer that a
// wait held back and that needs nothing more from the database. So where that read fails, the one before it stands while the
// caller saw every row and its access epoch stands. Any other answer asks CallerAfterWait, and a failed read ends it.
func (s *Server) ViewerAfterWait(ctx context.Context) (context.Context, model.Viewer, error) {
	again, viewer, err := SnapshotViewerOf(ctx, s.Database())
	if err == nil {
		return again, viewer, heldMemberRefusal(again, viewer)
	}
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if carried && lazy.Read.Load() && access.SeesEveryRow(lazy.Viewer) && lazy.Epoch == s.SocketAccess.Epoch() {
		s.Log().WarnContext(ctx, "dispatch: cannot read the caller's projects again after a wait, so the read before it stands",
			append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		return ctx, lazy.Viewer, nil
	}
	return again, viewer, ViewerReadRefusal(err)
}

// ViewerHidingRows is the caller's own view, and whether any row is hidden from it.
func (s *Server) ViewerHidingRows(r *http.Request, caller model.Actor) (viewer model.Viewer, hides bool, err error) {
	viewer, err = s.RequestViewer(RequestWithViewer(r, caller).Context())
	return viewer, err == nil && !access.SeesEveryRow(viewer), err
}

func (s *Server) RequestReader(r *http.Request) model.Actor {
	actor, _, _ := AdmittedCallerOf(r)
	return actor
}

var EveryReader = model.Actor{}
