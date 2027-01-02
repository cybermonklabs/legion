package results

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/result-carries/dry-run", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:       routing.SightPath,
		OwnerRules:  []ownerrule.Rule{store.OwnerJudgesChecks, store.OwnerWalksIssueTree, store.OwnerStoresPullRequestHeads},
		Description: "Preview the line POST /issues/{key}/result-carries would answer. It takes the same body and checks the carry without storing a result or appending an event. A closed issue, a screenshot and a check reworded while writing are judged only by the record. " + resultCarryDescription,
		Handler:     (&Server{Server: s}).dryRunResultCarry,
		GoingExempt: "a dry run writes nothing; dispatch_result's record row is the write",
		Resource:    "dry-run", Kind: routing.KindComputation,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: checkkit.CarryCheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: checkResultDryRun{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: carryResultRefusals(),
	}
})
