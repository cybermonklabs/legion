package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/subscribers",
	Auth:        authAny,
	Description: "Sessions subscribed to an issue's topics. Any credential that can read the issue's project may call it; an issue of a project the caller cannot read answers 404 NOT_FOUND, as an issue that does not exist does.",
	Handler:     (*server).listIssueSubscribers,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/subscribers"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []subscriber{}},
})
