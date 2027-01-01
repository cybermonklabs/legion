package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/result-carries/dry-run", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight:       core.SightPathForAPI,
		Description: "Preview the line POST /issues/{key}/result-carries would answer. It takes the same body and checks the carry without storing a result or appending an event. A closed issue, a screenshot and a check reworded while writing are judged only by the record. " + resultCarryDescription,
		Handler:     (&Server{Server: s}).dryRunResultCarry,
		Resource:    "dry-run", Kind: core.KindComputationForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: checkkit.CarryCheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: checkResultDryRun{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Refusals:    carryResultRefusals(),
		RefusalForm: core.RefusalProblem,
		Going:       goingapi.Declared{LeftOut: "it is the dry run of a result carry and changes nothing"},
	}
})
