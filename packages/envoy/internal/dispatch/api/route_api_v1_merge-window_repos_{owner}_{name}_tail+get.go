package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/merge-window/repos/{owner}/{name}/tail",
	Auth:        authAny,
	Description: mergeWindowTailDescription("{owner}/{name}"),
	Handler:     (*server).getMergeWindowTail,
	Successor:   successorIs(http.MethodGet, "/repositories/{owner}/{repo}/merge-window-tail", "repo={name}"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: delivery.WindowTail{}},
})
