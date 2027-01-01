package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Caller: core.CallerRule{Kind: core.CallerSignInPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Going:       goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight:       core.SightOwnForAPI,
		Description: "Undo the signed-in person's own finished run. No request body. The server writes back only the fields still as the run left them. It reports the fields kept because a later writer changed them, and each change whose reversal Dispatch refused, with the reason. A refused change keeps its Undo, so a later Undo tries it again. A run that made a change before an update of Dispatch in a form the update cannot reverse is 409 GOING_PLAN_FROM_EARLIER, in the words its read gives in no_undo, and none of its changes is reversed.",
		Handler:     (&Server{Server: s}).reverseGoingRun, Resource: "reversal", Kind: core.KindSingletonForAPI,
		Scope:                  core.ScopeDeploymentForAPI,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingplan.Undo{}, Also: []core.RouteAnswer{{Status: http.StatusForbidden}}},
		AuthorizeBeforeRun:     (&Server{Server: s}).authorizeGoingReversal,
		AuthorizeRequestKey:    (&Server{Server: s}).authorizeGoingPlanKey,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredGoingReversal,
		Resumes:                true,
		IDs:                    &core.IdRoute{Reason: "reversal names only a run the current signed-in person owns"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingReversalBeforeEnd, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingReversalFromEarlierServer, Code: apicode.GoingPlanFromEarlier},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired}, issues.GraphMovedRefusal,
			{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			{Condition: apicode.RankPlacementContended, Code: apicode.RankContended},
			issues.ParentStatusConflictRefusal, core.DocumentServiceDownRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
