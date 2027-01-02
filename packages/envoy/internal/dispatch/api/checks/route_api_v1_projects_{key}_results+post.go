package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/projects/{key}/results",
	Caller:  core.CallerRule{Kind: core.CallerResultsTokenForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Record one result of one check of the spec files, written by the CI job that ran it {commit, check, verdict, observed}: only a results token, which the secrets broker mints for one GitHub Actions run, writes it (403 RESULTS_SCOPE_REQUIRED for every other credential), and any other body member is 400 RESULT_INPUT naming it. " +
		specResultProofText + " 503 CHECK_RUN_UNREADABLE, FILES_UNREADABLE or WORKFLOW_UNREADABLE when GitHub does not answer. " +
		specResultKeptText,
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).RecordSpecCheckResult(arg0, arg1)
	},
	GoingExempt: "only a CI job's results token writes it, and the going loop acts as an agent session",

	WriteClass:   core.ScopeProjectForAPI,
	Successor:    core.SuccessorIs(http.MethodPost, "/projects/{key}/spec-check-results"),
	ResultsScope: true,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.SpecCheckResult{}, Request: specCheckResultInput{},
	},
})
