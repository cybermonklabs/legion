package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/plan-review", Caller: routing.Caller{Kind: routing.CallerSignInApprove}, Versions: routing.OnlyV2,
		Sight:       routing.SightOwn,
		Description: "Approve or reject the displayed version of your run's plan with your current sign-in. Approval runs only rows sent with tick: true and skips rows that need an omitted change. If a value changed, the same run waits for review again without its previous lease.",
		Handler:     (&server{Server: s}).reviewGoingPlan, Resource: "plan-review", Kind: routing.KindSingleton,
		Body:                   routing.RequestBody{Kind: routing.BodyJSON, Type: goingReviewInput{}},
		Scope:                  routing.ScopeDeployment,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []routing.StatusBody{{Status: http.StatusForbidden}}},
		AuthorizeRequestKey:    (&server{Server: s}).authorizeGoingPlanKey,
		AuthorizeStoredSuccess: (&server{Server: s}).authorizeStoredGoingPlan,
		IDs:                    &routing.IDRoute{Reason: "review changes only the signed-in person's run"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired},
			core.TransactionPastBoundRefusal, core.CommitPastBoundRefusal},
	}
})
