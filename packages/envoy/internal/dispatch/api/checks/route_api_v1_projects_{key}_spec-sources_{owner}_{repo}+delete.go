package checks

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	Caller:      routing.Caller{Kind: routing.CallerSettingsOrController},
	Sight:       routing.SightProjectSettings,
	Description: "Remove a repository from a project's spec sources. The route needs the settings scope, as every write of a setting does: a credential the deployment configured, the shared token or a pod's, holds none and is 403 OAUTH_SCOPE_REQUIRED. Appends settings.spec_source.updated with deleted true, which names its writer. 204; 404 SOURCE_NOT_FOUND when the repository is no source of the project.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).deleteSpecSource(arg0, arg1)
	},
	GoingExempt: apiaccess.GoingWriteSpecSources,
	WriteClass:  routing.ScopeProject,
	Shape:       core.RouteShape{Status: http.StatusNoContent},
})
