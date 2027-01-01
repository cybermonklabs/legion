package checks

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	Caller:      routing.Caller{Kind: routing.CallerSettingsOrController},
	Sight:       routing.SightProjectSettings,
	Description: "Remove one architecture source of a project and the components it projected; every other source's components stay. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).deleteArchitectureSource(arg0, arg1)
	},
	GoingExempt: apiaccess.GoingWriteArchitecture,
	Successor:   core.SuccessorIs(http.MethodDelete, "/projects/{key}/architecture-sources/{owner}/{repo}"),
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true,
	},
})
