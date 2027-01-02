package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Caller: routing.Caller{Kind: routing.CallerSignInPerson}, Versions: routing.OnlyV2,
		Sight:       routing.SightOwn,
		OwnerRules:  []ownerrule.Rule{store.OwnerReadsIssueInheritance},
		Description: "Undo the signed-in person's own finished run. No request body. The server writes back only the fields still as the run left them and reports fields kept because a later writer changed them.",
		Handler:     (&Server{Server: s}).reverseGoingRun, Resource: "reversal", Kind: routing.KindSingleton,
		Scope:                  routing.ScopeDeployment,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingplan.Undo{}, Also: []routing.StatusBody{{Status: http.StatusForbidden}}},
		AuthorizeBeforeRun:     (&Server{Server: s}).authorizeGoingReversal,
		AuthorizeRequestKey:    (&Server{Server: s}).authorizeGoingPlanKey,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredGoingReversal,
		Resumes:                true,
		IDs:                    &routing.IDRoute{Reason: "reversal names only a run the current signed-in person owns"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingReversalBeforeEnd, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.GoingReversalMetAnotherWrite, Code: apicode.WriteConflict}, issues.GraphMovedRefusal,
			core.DocumentServiceDownRefusal},
	}
})
