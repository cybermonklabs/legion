package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Remove a repository from a project's spec sources. This can take the repository's issues out of the person gate, so the route needs the person scope: a credential the deployment configured, the shared token or a pod's, holds none and is 403 OAUTH_SCOPE_REQUIRED. Appends settings.spec_source.updated with deleted true, which names the person as its writer. 204; 404 SOURCE_NOT_FOUND when the repository is no source of the project.",
	Handler:     (*server).deleteSpecSource,
	WriteClass:  scopeProject,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape:       routeShape{Status: http.StatusNoContent},
})
