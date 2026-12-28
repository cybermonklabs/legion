package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/role-holders",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "The fold of the set the Legion daemon last published, one session per role: {issue, holders, revision}, each holder {role, session, recorded_at}, Legion's six roles in workflow order and then each other role, a role the issue's plan defines, by name, [] when no session holds a role, and " + issueRoleHolderRevisionText + "; a PUT names it as expected_revision. A closed issue's read too. An issue Dispatch does not know is 404 ISSUE_NOT_FOUND.",
	Handler:     (*server).getIssueRoleHolders,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/role-holder-set"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: issueRoleHolders{}},
})
