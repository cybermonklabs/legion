package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	Auth:        authAny,
	Sight:       sightProjectSettings,
	Description: "Remove a repository from a project's spec sources. The route needs the settings scope, as every write of a setting does: a credential the deployment configured, the shared token or a pod's, holds none and is 403 OAUTH_SCOPE_REQUIRED. Appends settings.spec_source.updated with deleted true, which names its writer. 204; 404 SOURCE_NOT_FOUND when the repository is no source of the project.",
	Handler:     (*server).deleteSpecSource,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass:       scopeProject,
	OAuthScopes:      settingsScope,
	OAuthAlternative: controllerRule,
	Shape:            routeShape{Status: http.StatusNoContent},
})
