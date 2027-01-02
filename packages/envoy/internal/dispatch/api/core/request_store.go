package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type requestPoolKey struct{}

// StoreOf is the store for the statements that a request's handler makes for its caller: the request pool's on a route that
// sets OnRequestPool, and the tables' owner's on every other. What the server does for no single caller asks Deps.Store.
func (s *Server) StoreOf(ctx context.Context) *store.Store {
	if onRequestPool, _ := ctx.Value(requestPoolKey{}).(bool); onRequestPool {
		return s.Deps.Requests
	}
	return s.Deps.Store
}

// WithoutRequestPool is ctx for what a handler on the request pool does as the tables' owner: the server's own records, and
// another route that it serves inside its own request, which chooses its store by its own declaration.
func WithoutRequestPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestPoolKey{}, false)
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
		viewer := StoreViewerOf(held)
		viewer.HeldTo = tie.Key()
		next(w, r.WithContext(context.WithValue(store.WithViewer(r.Context(), viewer), requestPoolKey{}, true)))
	}
}
