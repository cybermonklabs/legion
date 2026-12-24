package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}", ProjectOf: projectPathProject,
	Auth:             authAny,
	Sight:            SightProjectSettings,
	Description:      "Remove one architecture source of a project and the components it projected; every other source's components stay. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	Handler:          (*server).deleteArchitectureSource,
	GoingExempt:      goingWriteArchitecture,
	Successor:        successorIs(http.MethodDelete, "/projects/{key}/architecture-sources/{owner}/{repo}"),
	WriteClass:       scopeProject,
	OAuthScopes:      settingsScope,
	OAuthAlternative: ControllerRule,
	Shape: routeShape{
		Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true,
	},
})
