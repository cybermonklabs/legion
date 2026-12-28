package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Auth: authSignIn, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Undo the signed-in person's own finished run. No request body. The server writes back only the fields still as the run left them and reports fields kept because a later writer changed them.",
		Handler:     s.reverseGoingRun, Resource: "reversal", Kind: kindSingleton,
		Scope: scopeDeployment, OAuthScopes: routeScopeSet{model.ScopePerson},
		Shape:                   routeShape{Status: http.StatusOK, Response: goingplan.Undo{}, Also: []routeAnswer{{Status: http.StatusForbidden}}},
		AuthorizeBeforeGoingRun: s.authorizeGoingReversalKey,
		AuthorizeRequestKey:     s.authorizeGoingPlanKey,
		AuthorizeStoredSuccess:  s.authorizeStoredGoingReversal,
		KeyResumes:              true,
		IDs:                     &idRoute{Reason: "reversal names only a run the current signed-in person owns"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingReversalBeforeEnd, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			documentServiceDownRefusal, envoyUnreachableRefusal},
	}
})
