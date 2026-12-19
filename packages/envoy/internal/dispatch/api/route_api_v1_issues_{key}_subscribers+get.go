package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/subscribers",
	Auth:        authAny,
	Description: "Sessions subscribed to an issue's topics, for every authenticated caller that sees the issue's project, but no session that holds a Legion role of a project the caller does not see, or that the listener's Legion agent registry names an agent of one, a stopped agent's included; an issue that does not exist, or is of a project the caller does not see, is 404 ISSUE_NOT_FOUND.",
	Handler:     (*server).listIssueSubscribers,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/subscribers"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []subscriber{}},
})
