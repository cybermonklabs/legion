package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules:            []store.OwnerRule{store.OwnerReadsGoingRunGrant, store.OwnerReadsGoingLaterWrites, store.OwnerReversesOwnRun},
		Method:                http.MethodPut,
		Pattern:               "/going-runs/{id}/reversal",
		Caller:                callerRule{Kind: callerSignInPerson},
		Versions:              onlyV2,
		Sight:                 sightOwn,
		Description:           "Undo the signed-in person's own finished run. No request body. The server writes back only the fields still as the run left them and reports fields kept because a later writer changed them. Where a project is private, unavailable counts the changes that the undo neither reversed nor shows, because what they changed does not exist or is not available to the person; where that is every change, the undo is refused (409 GOING_PLAN_CHANGED).",
		Handler:               s.reverseGoingRun,
		Resource:              "reversal",
		Kind:                  kindSingleton,
		Scope:                 scopeDeployment,
		Shape:                 routeShape{Status: http.StatusOK, Response: goingplan.Undo{}, Also: []routeAnswer{{Status: http.StatusForbidden}}},
		AuthorizeRequestKey:   s.authorizeGoingReversalKey,
		AuthorizeStoredAnswer: s.authorizeStoredGoingReversal,
		IDs:                   &idRoute{Reason: "reversal names only a run the current signed-in person owns"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingReversalBeforeEnd, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired}},
	}
})
