package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/going-runs/{id}/plan-revisions", Caller: callerRule{Kind: callerSignInApprove}, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Revise the replacement text of a waiting document suggestion. The revised plan stays waiting for approval and has a new version.",
		Handler:     s.reviseGoingPlan, Resource: "plan-revisions", Kind: kindCollection,
		Body:                   requestBody{Kind: bodyJSON, Type: goingRevisionInput{}},
		Scope:                  scopeDeployment,
		Shape:                  routeShape{Status: http.StatusCreated, Response: goingplan.Plan{}, Also: []routeAnswer{{Status: http.StatusForbidden}}},
		AuthorizeRequestKey:    s.authorizeGoingPlanKey,
		AuthorizeStoredSuccess: s.authorizeStoredGoingPlan,
		IDs:                    &idRoute{Reason: "revision changes only the signed-in person's run"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired}},
	}
})
