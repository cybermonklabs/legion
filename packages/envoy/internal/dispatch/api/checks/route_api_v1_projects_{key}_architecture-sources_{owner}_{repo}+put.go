package checks

import (
	"net/http"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	Caller:  routing.Caller{Kind: routing.CallerSettingsOrController},
	Sight:   routing.SightProjectSettings, OnRequestPool: true,
	OwnerRules:  []ownerrule.Rule{store.OwnerJudgesCheckMap},
	Description: "Add a repository as an architecture source of a project, or change the branch of the source it is {branch}, after proving the GitHub App can read it and that branch is the name of a branch it has; a missing branch, a commit SHA, a relative ref (main~1, HEAD) or a refs/ path is 409 SOURCE_ACCESS naming the value and the repository, as a credential problem is, and nothing is written. A re-save resets the source's sync bookkeeping and keeps its components. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putArchitectureSource(arg0, arg1)
	},
	GoingExempt: apiaccess.GoingWriteArchitecture,
	Successor:   core.SuccessorIs(http.MethodPut, "/projects/{key}/architecture-sources/{owner}/{repo}"),
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.ArchitectureSource{}, Request: putArchitectureSourceInput{},
	},
})
