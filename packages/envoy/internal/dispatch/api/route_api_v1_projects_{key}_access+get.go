package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/access",
	Auth:        authAny,
	Description: "Read the project's owner, visibility, and access list. closing_since is when the project's closing state began, the first step of its owner's switch to private, and is absent while it is in none. A hidden or missing project is 404 PROJECT_NOT_FOUND.",
	Handler:     (*server).getProjectAccess,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
})
