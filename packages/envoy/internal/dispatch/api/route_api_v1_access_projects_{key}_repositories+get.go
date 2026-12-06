package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/access/projects/{key}/repositories",
	Auth:        authBearer,
	Description: "Read the project's complete canonical repository set as a verified service account listed in DISPATCH_ACCESS_ACCOUNTS. Public projects resolve every issue through its own repository, nearest ancestor or default. Closing and private projects give the durable fenced set and verified repository_ids. Names are byte-sorted and unique; an unresolved chain fails the whole answer. Other authenticated callers receive 403 ACCESS_ACCOUNT_REQUIRED; an unknown project is 404 PROJECT_NOT_FOUND.",
	Handler:     (*server).getProjectRepositoriesAnswer,
	Successor:   successorIs(http.MethodGet, "/access-answers/{key}/repositories"),
	Read:        readNoHistory,
	Shape:       routeShape{Status: http.StatusOK, Response: projectRepositoriesAnswer{}},
})
