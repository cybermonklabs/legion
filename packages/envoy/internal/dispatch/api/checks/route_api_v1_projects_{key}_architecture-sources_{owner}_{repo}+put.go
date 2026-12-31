package checks

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	Caller:      core.CallerRule{Kind: core.CallerSettingsOrControllerForAPI},
	Sight:       core.SightProjectSettingsForAPI,
	Description: "Add a repository as an architecture source of a project, or change the branch of the source it is {branch}, after proving the GitHub App can read it and that branch is the name of a branch it has; a missing branch, a commit SHA, a relative ref (main~1, HEAD) or a refs/ path is 409 SOURCE_ACCESS naming the value and the repository, as a credential problem is, and nothing is written. A re-save resets the source's sync bookkeeping and keeps its components. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).putArchitectureSource(arg0, arg1)
	},
	GoingExempt: apiaccess.GoingWriteArchitecture,
	Successor:   core.SuccessorIs(http.MethodPut, "/projects/{key}/architecture-sources/{owner}/{repo}"),
	WriteClass:  core.ScopeProjectForAPI,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.ArchitectureSource{}, Request: putArchitectureSourceInput{},
	},
})
