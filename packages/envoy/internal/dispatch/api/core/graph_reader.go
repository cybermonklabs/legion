package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	again, viewer, err := s.readCallerAgain(ctx)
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
