package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/projects/{key}/proven-sessions",
	Caller:  routing.Caller{Kind: routing.CallerSettingsOrController},
	Sight:   routing.SightProjectSettings,
	Description: "Turn off the project's proven-sessions setting. The route needs the settings scope, as every write of a setting does. A credential the deployment configured, the shared token or a pod's, holds none and is 403 OAUTH_SCOPE_REQUIRED. A token scoped to another project needs the settings scope too. A token scoped to one project gets 403 PROJECT_SCOPE for a project that does not exist and for a private project that it does not name or that the person it acts for does not see. Any other caller gets 404 PROJECT_NOT_FOUND for a project that does not exist. A DELETE on a project that has the setting off changes nothing and appends no event. A change appends project.updated, which names its writer. The answer is the project as GET /api/v1/projects lists it." +
		" A project-scoped credential receives the same 403 PROJECT_SCOPE for an unknown project and for a " +
		"private project it does not name. The project.updated payload is the project row after the change.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).deleteProjectProvenSessions(arg0, arg1)
	},
	GoingExempt: goingWriteProvenSessions,
	Successor:   core.SuccessorIs(http.MethodPatch, "/projects/{key}"),
	WriteClass:  routing.ScopeProject,
	Shape:       core.RouteShape{Status: http.StatusOK, Response: model.Project{}},
})
