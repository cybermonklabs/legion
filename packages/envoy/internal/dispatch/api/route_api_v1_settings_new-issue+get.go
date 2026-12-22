package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/settings/new-issue",
	Auth:        authAny,
	Description: "The label that the search bar adds to a new issue, from DISPATCH_NEW_ISSUE_LABEL. An empty value adds no label. Session is always empty for compatibility with open dashboard tabs.",
	Handler:     (*server).getNewIssueSettingsV1,
	Successor:   successorIs(http.MethodGet, "/settings/new-issue"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: newIssueSettings{}},
})
