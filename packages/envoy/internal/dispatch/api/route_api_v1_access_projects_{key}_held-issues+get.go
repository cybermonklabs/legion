package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/access/projects/{key}/held-issues",
	Auth:        authBearer,
	Description: "Read the asked project's own held issue keys as a verified service account listed in DISPATCH_ACCESS_ACCOUNTS. Closing or private projects list every own key. Public projects list issues under a closing or private ancestor across any project, and incomplete cyclic or excessive-depth chains while another project is closing or private. Keys are byte-sorted and unique; an empty list is []. Other authenticated callers receive 403 ACCESS_ACCOUNT_REQUIRED before any project read; an unknown project is 404 PROJECT_NOT_FOUND. A failed read is 503 DATABASE_UNAVAILABLE with no held_issues or partial answer.",
	Handler:     (*server).getProjectHeldIssuesAnswer,
	Successor:   successorIs(http.MethodGet, "/access-answers/{key}/held-issues"),
	Read:        readNoHistory,
	Shape:       routeShape{Status: http.StatusOK, Response: projectHeldIssuesAnswer{}},
})
