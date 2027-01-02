package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// requestPoolKey marks the context of a route on the request pool. Its value is the one project that the caller's token
// writes to, empty for a token that names none.
type requestPoolKey struct{}

// StoreOf is the store for the statements that a request's handler makes for its caller: the request pool's on a route that
// sets OnRequestPool, and the tables' owner's on every other. What the server does for no single caller asks Deps.Store.
func (s *Server) StoreOf(ctx context.Context) *store.Store {
	if _, onRequestPool := ctx.Value(requestPoolKey{}).(string); onRequestPool {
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

func withRequestPoolViewer(ctx context.Context, held model.Viewer, heldTo string) context.Context {
	viewer := StoreViewerOf(held)
	viewer.HeldTo = heldTo
	return context.WithValue(store.WithViewer(ctx, viewer), requestPoolKey{}, heldTo)
}

// readCallerAgain reads ctx's caller again, and answers the context whose server checks and row policies both judge by what it
// read. The one project that the token writes to stays, since nobody checks the token again. A viewer that the server gave
// itself is not read again, and the row policies keep theirs.
func (s *Server) readCallerAgain(ctx context.Context) (context.Context, model.Viewer, error) {
	again, viewer, err := SnapshotViewerOf(ctx, s.Database())
	if heldTo, onRequestPool := ctx.Value(requestPoolKey{}).(string); err == nil && onRequestPool && again != ctx {
		again = withRequestPoolViewer(again, viewer, heldTo)
	}
	return again, viewer, err
}
