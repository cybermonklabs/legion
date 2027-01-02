package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type requestPoolKey struct{}

// StoreOf is the store for the statements that a request's handler makes for its caller: the request pool's on a route that
// sets OnRequestPool, and the tables' owner's on every other. What the server does for no single caller asks Deps.Store.
//
// A read at a past time gets the tables' owner's store on each route, and the server's own checks decide what it shows. It
// finds what stood then by the payloads of events, and under a row policy no index is searched by a member of a payload.
func (s *Server) StoreOf(ctx context.Context) *store.Store {
	_, atCut := asof.CutFrom(ctx)
	if _, onRequestPool := ctx.Value(requestPoolKey{}).(string); onRequestPool && !atCut {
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
		held, _ := ViewerFrom(r.Context())
		next(w, r.WithContext(withRequestPoolViewer(r.Context(), held, tie.Key())))
	}
}

// OffRequestPool gives next a context whose store is the tables' owner's, also where a route on the request pool serves next
// inside its own request.
func (s *Server) OffRequestPool(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, onRequestPool := r.Context().Value(requestPoolKey{}).(string); onRequestPool {
			r = r.WithContext(context.WithValue(r.Context(), requestPoolKey{}, nil))
		}
		next(w, r)
	}
}

func withRequestPoolViewer(ctx context.Context, held model.Viewer, heldTo string) context.Context {
	viewer := StoreViewerOf(held)
	viewer.HeldTo = heldTo
	return context.WithValue(store.WithViewer(ctx, viewer), requestPoolKey{}, heldTo)
}

func (s *Server) readCallerAgain(ctx context.Context) (context.Context, model.Viewer, error) {
	again, viewer, err := SnapshotViewerOf(ctx, s.Database())
	if heldTo, onRequestPool := ctx.Value(requestPoolKey{}).(string); err == nil && onRequestPool && again != ctx {
		again = withRequestPoolViewer(again, viewer, heldTo)
	}
	return again, viewer, err
}
