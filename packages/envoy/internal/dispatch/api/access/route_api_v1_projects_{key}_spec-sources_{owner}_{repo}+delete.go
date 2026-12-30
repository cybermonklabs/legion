package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	Caller:      core.CallerRule{Kind: core.CallerSettingsOrControllerForAPI},
	Sight:       core.SightProjectSettingsForAPI,
	Description: "Remove a repository from a project's spec sources. The route needs the settings scope, as every write of a setting does: a credential the deployment configured, the shared token or a pod's, holds none and is 403 OAUTH_SCOPE_REQUIRED. Appends settings.spec_source.updated with deleted true, which names its writer. 204; 404 SOURCE_NOT_FOUND when the repository is no source of the project.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).deleteSpecSource(arg0, arg1)
	},
	GoingExempt: goingWriteSpecSources,
	WriteClass:  core.ScopeProjectForAPI,
	Shape:       core.RouteShape{Status: http.StatusNoContent},
})
