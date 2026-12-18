package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1",
	Caller:      callerRule{Kind: callerNone},
	Sight:       sightDeployment,
	Description: "This index: every route with its method, auth, and purpose. Its docs member names the guide to the routes, " + routeIndexDocs + ".",
	Handler:     (*server).getRouteIndex,
	Successor:   successorIs(http.MethodGet, ""),
	// The other reads.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: routeIndex{}},
})
