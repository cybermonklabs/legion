package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/open",
	Auth:        authAny,
	Description: "Open asks in one scope, with counts: ?author_session= for one session's own, or ?project= for every open ask on a project's issues and documents; exactly one is required. A ?project= read also carries default_assignee, the login of the person the project defaults to, whom a question on an issue nobody holds reaches, or null where no project has the key: every credential that may make this read reads it, the shared token and a pod's among them, also where no open ask waits on that person. An ?author_session= read carries no default_assignee. Listing every project's default and moving one still need the person scope.",
	Handler:     (*server).listOpenAsks,
	Successor:   successorIs(http.MethodGet, "/asks?state=open"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the asks that were open at the cut. The answer's as_of is the cut, and each age_seconds counts from the cut. A ?project= read answers the project as it stood at the cut: default_assignee is null where no project had the key then, and the answer leaves it out where the records at the cut do not give the project's default assignee."},
	Shape:       routeShape{Status: http.StatusOK, Response: openAsksResponse{}, Params: openAsksQuery{}},
})
