package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type requestPoolKey struct{}

func requestPoolOf(ctx context.Context) (heldTo string, onRequestPool bool) {
	heldTo, onRequestPool = ctx.Value(requestPoolKey{}).(string)
	return heldTo, onRequestPool
}

// StoreOf is the store for the statements that a request's handler makes for its caller: the request pool's on a route that
// sets OnRequestPool, and the tables' owner's on every other, and for a read at a past time (asof.CutFrom), whose look-ups in
// events a row policy keeps from their indexes. What the server does for no single caller asks Deps.Store.
func (s *Server) StoreOf(ctx context.Context) *store.Store {
	_, past := asof.CutFrom(ctx)
	if _, onRequestPool := requestPoolOf(ctx); onRequestPool && !past {
		return s.Deps.Requests
	}
	return s.Deps.Store
}

// OnRequestPool gives next a context whose store is the request pool's (StoreOf), and whose viewer is the one that the server's
// own checks judge the request by, with the one project that the caller's token writes to.
func (s *Server) OnRequestPool(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, _, _, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		tie, err := s.CallerProject(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		next(w, r.WithContext(withRequestPoolViewer(r.Context(), tie.Key())))
	}
}

// OffRequestPool gives next a context whose store is the tables' owner's, also where a route on the request pool serves next
// inside its own request.
func (s *Server) OffRequestPool(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, onRequestPool := requestPoolOf(r.Context()); onRequestPool {
			r = r.WithContext(context.WithValue(r.Context(), requestPoolKey{}, nil))
		}
		next(w, r)
	}
}

func withRequestPoolViewer(ctx context.Context, heldTo string) context.Context {
	held, _ := ViewerFrom(ctx)
	viewer := StoreViewerOf(held)
	viewer.HeldTo = heldTo
	return context.WithValue(store.WithViewer(ctx, viewer), requestPoolKey{}, heldTo)
}

func (s *Server) readCallerAgain(ctx context.Context) (context.Context, model.Viewer, error) {
	again, viewer, err := SnapshotViewerOf(ctx, s.Database())
	if heldTo, onRequestPool := requestPoolOf(ctx); err == nil && onRequestPool && again != ctx {
		again = withRequestPoolViewer(again, heldTo)
	}
	return again, viewer, err
}
