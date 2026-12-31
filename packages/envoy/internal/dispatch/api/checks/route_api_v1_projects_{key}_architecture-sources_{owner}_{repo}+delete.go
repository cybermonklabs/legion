package checks

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	Caller:      core.CallerRule{Kind: core.CallerSettingsOrControllerForAPI},
	Sight:       core.SightProjectSettingsForAPI,
	Description: "Remove one architecture source of a project and the components it projected; every other source's components stay. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).deleteArchitectureSource(arg0, arg1)
	},
	GoingExempt: apiaccess.GoingWriteArchitecture,
	Successor:   core.SuccessorIs(http.MethodDelete, "/projects/{key}/architecture-sources/{owner}/{repo}"),
	WriteClass:  core.ScopeProjectForAPI,
	Shape: core.RouteShape{
		Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true,
	},
})
