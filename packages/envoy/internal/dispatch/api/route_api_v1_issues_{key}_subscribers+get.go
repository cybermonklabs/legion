package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/subscribers",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Sessions subscribed to an issue's topics, and each session with an open unsubscribe request on the issue that Envoy still knows, for every authenticated caller that sees the issue's project; an issue that does not exist, or is of a project the caller does not see, is 404 ISSUE_NOT_FOUND.",
	Handler:     (*server).listIssueSubscribers,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/subscribers"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []subscriber{}},
})
