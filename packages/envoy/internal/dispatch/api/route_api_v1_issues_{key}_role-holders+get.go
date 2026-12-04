package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/role-holders",
	Auth:        authAny,
	Description: "The session that holds each role of this issue, as the Legion daemon last published it: {issue, holders, revision}, each holder {role, session, recorded_at}, Legion's six roles in workflow order and then each role the deployment defines by name, [] when no session holds a role, and revision the set's revision: 0 for a set that no write changed, and one more for each write that changed its pairs since, a write of an earlier build of Dispatch included, while no other write moves it; a PUT names it as expected_revision. A closed issue's read too. An issue Dispatch does not know is 404 ISSUE_NOT_FOUND.",
	Handler:     (*server).getIssueRoleHolders,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/role-holder-set"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: issueRoleHolders{}},
})
