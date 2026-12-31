package checks

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	Caller:      core.CallerRule{Kind: core.CallerSettingsOrControllerForAPI},
	Sight:       core.SightProjectSettingsForAPI,
	Description: "Name a repository a spec source of a project {branch}, the repository whose approved spec of The Spec the project holds, or change the branch of the one it is, after proving the GitHub App can read it and that branch is the name of a branch it has; a missing branch, a commit SHA, a relative ref (main~1, HEAD) or a refs/ path is 409 SOURCE_ACCESS naming the value and the repository, as a credential problem is, and nothing is written. A source stays on until it is removed. Every save needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise). Appends settings.spec_source.updated and answers 200 the source. A blank branch is 400 SOURCE_INPUT, and a project that does not exist is 404.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).putSpecSource(arg0, arg1)
	},
	GoingExempt: apiaccess.GoingWriteSpecSources,
	WriteClass:  core.ScopeProjectForAPI,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.SpecSource{}, Request: putSpecSourceInput{},
	},
})
