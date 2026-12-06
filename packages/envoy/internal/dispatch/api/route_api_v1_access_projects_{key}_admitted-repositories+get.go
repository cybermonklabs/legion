package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/access/projects/{key}/admitted-repositories",
	Auth:        authBearer,
	Description: "Read {project, repositories}: the repositories a session preservation service may push the project's work to, read from the database at each request. A closing or private project lists its admitted repositories, both names of a renamed one included, and no repository that only an open join names; a public project lists what GET /api/v1/access/projects/{key}/repositories lists. Names are sorted byte-wise and unique, and [] lists none. A read that fails before or after it began is 503 DATABASE_UNAVAILABLE with no list. Readers are the verified service accounts listed in DISPATCH_ACCESS_ACCOUNTS, the verified subject DISPATCH_CLOSING_CONFIRMERS declares for session-watch, and a DISPATCH_PRIVACY_READERS subject for its own project, whose other keys are 404 PROJECT_NOT_FOUND. Other authenticated callers receive 403 ACCESS_ACCOUNT_REQUIRED; an unknown project is 404 PROJECT_NOT_FOUND.",
	Handler:     (*server).getAdmittedRepositories,
	Read:        readNoHistory,
	Successor:   successorIs(http.MethodGet, "/access-answers/{key}/admitted-repositories"),
	Shape:       routeShape{Status: http.StatusOK, Response: admittedRepositoriesAnswer{}},
})
