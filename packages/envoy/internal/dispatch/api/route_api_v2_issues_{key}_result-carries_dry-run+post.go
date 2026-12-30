package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree, store.OwnerJudgesChecks},
		Method:     http.MethodPost, Pattern: "/issues/{key}/result-carries/dry-run", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight:       core.SightPathForAPI,
		Description: "Preview the line POST /issues/{key}/result-carries would answer. It takes the same body and checks the carry without storing a result or appending an event. A closed issue, a screenshot and a check reworded while writing are judged only by the record. " + resultCarryDescription,
		Handler:     (&server{Server: s}).dryRunResultCarry,
		GoingExempt: "a dry run writes nothing; dispatch_result's record row is the write",
		Resource:    "dry-run", Kind: core.KindComputationForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.CarryCheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: checkResultDryRun{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Refusals: carryResultRefusals(),
	}
})
