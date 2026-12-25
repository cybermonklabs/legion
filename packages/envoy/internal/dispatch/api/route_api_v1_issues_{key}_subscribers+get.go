package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/subscribers",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Sessions subscribed to an issue's topics whose proved registrations the authenticated caller can reach. An issue that does not exist or whose project the caller cannot see is 404 ISSUE_NOT_FOUND.",
	Handler:     (*server).listIssueSubscribers,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/subscribers"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []subscriber{}},
})
