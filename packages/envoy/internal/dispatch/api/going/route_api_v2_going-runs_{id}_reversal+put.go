package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Caller: routing.Caller{Kind: routing.CallerSignInPerson}, Versions: routing.OnlyV2,
		Going:       goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight:       routing.SightOwn,
		Description: "Undo the signed-in person's own finished run. No request body. The server writes back only the fields still as the run left them. It reports the fields kept because a later writer changed them, and each change whose reversal Dispatch refused, with the reason. A refused change keeps its Undo, so a later Undo tries it again. A run that made a change before an update of Dispatch in a form the update cannot reverse is 409 GOING_PLAN_FROM_EARLIER, in the words its read gives in no_undo, and none of its changes is reversed.",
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
			{Condition: apicode.GoingReversalFromEarlierServer, Code: apicode.GoingPlanFromEarlier},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.GoingReversalMetAnotherWrite, Code: apicode.WriteConflict}, issues.GraphMovedRefusal,
			{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			{Condition: apicode.RankPlacementContended, Code: apicode.RankContended},
			issues.ParentStatusConflictRefusal, core.DocumentServiceDownRefusal},
	}
})
