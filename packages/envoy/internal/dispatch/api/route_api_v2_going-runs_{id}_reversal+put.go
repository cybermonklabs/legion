package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Caller: core.CallerRule{Kind: core.CallerSignInPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightOwnForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerReadsIssueEligibility, store.OwnerReadsGoingLaterWrites, store.OwnerReversesOwnRun, store.OwnerKeepsOwnRun},
		Description: "Undo the signed-in person's own finished run. No request body. The server writes back only the fields still as the run left them and reports fields kept because a later writer changed them. Where a project is private, unavailable counts the changes that the undo neither reversed nor shows, because what they changed does not exist or is not available to the person; where that is every change, the undo is refused (409 GOING_PLAN_CHANGED).",
		Handler:     (&server{Server: s}).reverseGoingRun, Resource: "reversal", Kind: core.KindSingletonForAPI,
		Scope:                  core.ScopeDeploymentForAPI,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingplan.Undo{}, Also: []core.RouteAnswer{{Status: http.StatusForbidden}}},
		AuthorizeBeforeRun:     (&server{Server: s}).authorizeGoingReversal,
		AuthorizeRequestKey:    (&server{Server: s}).authorizeGoingPlanKey,
		AuthorizeStoredSuccess: (&server{Server: s}).authorizeStoredGoingReversal,
		Resumes:                true,
		IDs:                    &core.IdRoute{Reason: "reversal names only a run the current signed-in person owns"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingReversalBeforeEnd, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired}},
	}
})
