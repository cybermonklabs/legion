package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	issues := &Server{Server: s}
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/claim-plan", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Save the ordinary claim holder's outline of work on an open issue outside Legion. " +
			"The credential must prove the session currently holding the claim. " +
			"For the first write, send a new UUID as id, previous_version 0 and version 1. To revise, keep the id and send the current previous_version and the next version. " +
			"Read the current id and version in claim_tasks on GET /api/v2/issues/{key}/runs. A stale version or different id is 409 RUN_REPORT_CONFLICT. " +
			"Send the full list of tasks, each with an id, ordered steps and local needs. Unknown fields and missing, repeated or cyclic needs are 400 PLAN_INPUT. " +
			"A retry with the same Idempotency-Key and request bytes returns the saved answer while that caller still holds the ordinary claim. " +
			"Different bytes under a held key are refused with 422 KEY_REUSED. Each accepted write appends one quiet issue.claim_plan_changed event. " +
			"The outline is for readers. Saving it creates no plan document, task grant, run or attempt.",
		Handler:  issues.saveClaimPlan,
		Resource: "claim-plan", Kind: routing.KindSingleton,
		Body:                   routing.RequestBody{Kind: routing.BodyJSON, Type: claimPlanInput{}},
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: model.StepClaimPlan{}},
		Scope:                  routing.ScopeProject,
		ProjectOf:              routing.ProjectPathIssue,
		AuthorizeStoredSuccess: issues.authorizeStoredClaimPlan,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, stepWriterRefusal,
			core.OwnerBusyRefusal, core.IssueClosedRefusal, legionkit.RunReportConflictRefusal,
			{Condition: apicode.PlanInputInvalid, Code: apicode.PlanInput},
		},
	}
})
