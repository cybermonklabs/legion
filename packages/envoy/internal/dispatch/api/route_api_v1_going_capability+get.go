package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/going/capability",
	Auth:        authAny,
	Description: goingCapabilityDescription,
	Handler:     (*server).getGoingCapability,
	Successor:   successorIs(http.MethodGet, "/settings/text-model"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: goingCapability{}},
})
