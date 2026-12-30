package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/plan-review", Caller: callerRule{Kind: callerSignInApprove}, Versions: onlyV2,
		Going:       goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight:       sightOwn,
		Description: "Approve or reject the displayed version of your run's plan with your current sign-in. Approval needs you to still see everything the plan was made from; rejection does not. Approval runs only rows sent with tick: true and skips rows that need an omitted change. If a value changed, the same run waits for review again without its previous lease.",
		Handler:     s.reviewGoingPlan, Resource: "plan-review", Kind: kindSingleton,
		Body:                   requestBody{Kind: bodyJSON, Type: goingReviewInput{}},
		Scope:                  scopeDeployment,
		Shape:                  routeShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []routeAnswer{{Status: http.StatusForbidden}}},
		AuthorizeRequestKey:    s.authorizeGoingPlanKey,
		AuthorizeStoredSuccess: s.authorizeStoredGoingPlan,
		IDs:                    &idRoute{Reason: "review changes only the signed-in person's run"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSourceUnseen, Code: apicode.GoingPlanSourceLost},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.GoingNoRunWorker, Code: apicode.GoingChangesOff},
			transactionPastBoundRefusal, commitPastBoundRefusal},
	}
})
