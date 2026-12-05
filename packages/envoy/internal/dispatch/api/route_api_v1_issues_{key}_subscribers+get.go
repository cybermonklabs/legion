package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/subscribers",
	Caller:      callerRule{Kind: callerPerson},
	Description: "Sessions subscribed to an issue's topics.",
	Handler:     (*server).listIssueSubscribers,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/subscribers"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []subscriber{}},
})
