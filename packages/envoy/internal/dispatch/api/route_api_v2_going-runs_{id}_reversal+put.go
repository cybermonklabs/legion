package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Caller: callerRule{Kind: callerSignInPerson}, Versions: onlyV2,
		Going:       goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight:       sightOwn,
		Description: "Undo the signed-in person's own finished run. No request body. The server writes back only the fields still as the run left them and reports fields kept because a later writer changed them.",
		Handler:     s.reverseGoingRun, Resource: "reversal", Kind: kindSingleton,
		Scope:                  scopeDeployment,
		Shape:                  routeShape{Status: http.StatusOK, Response: goingplan.Undo{}, Also: []routeAnswer{{Status: http.StatusForbidden}}},
		AuthorizeRequestKey:    s.authorizeGoingReversalKey,
		AuthorizeStoredSuccess: s.authorizeStoredGoingReversal,
		Resumes:                true,
		IDs:                    &idRoute{Reason: "reversal names only a run the current signed-in person owns"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingReversalBeforeEnd, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired}},
	}
})
