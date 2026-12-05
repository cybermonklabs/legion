package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/handoffs/bodies",
	Auth:        authAny,
	Description: handoffBodiesReadText(apiV1),
	Handler:     (*server).getHandoffBodies,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/handoffs/bodies"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	// The bodies of several handoffs, each entry carrying field_trees as handoffRead does.
	Shape: routeShape{
		Status: http.StatusOK, Response: handoffBodies{}, Params: handoffBodiesQuery{},
	},
})
