package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/access/tokens",
	Auth:        authAny,
	Description: "List live personal tokens that name this project, newest first. The response omits project keys the caller cannot see. A visible project requires its owner, or the response is 403 PROJECT_OWNER_REQUIRED. A hidden or missing project is 404 PROJECT_NOT_FOUND.",
	Handler:     (*server).listProjectAgentTokens,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.ProjectAgentToken{}},
})
