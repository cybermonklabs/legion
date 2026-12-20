// Package api declares no declareRow, so the route reader can read none of the rows it would
// declare, and its body check calls an itemblocks that has lost Check.
package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

type server struct{}

type apiError struct{}

func blockBoundError(err error) *apiError { return nil }

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment})

func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	_ = blockBoundError(itemblocks.Bound("body", r.FormValue("body")))
}
