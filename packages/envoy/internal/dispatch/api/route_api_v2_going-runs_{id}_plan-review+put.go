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
		OwnerRules:             []store.OwnerRule{store.OwnerReadsIssueEligibility, store.OwnerReadsIssueInheritance, store.OwnerWalksIssueTree, store.OwnerReadsGoingRunGrant, store.OwnerKeepsOwnRun},
		Method:                 http.MethodPut,
		Pattern:                "/going-runs/{id}/plan-review",
		Caller:                 core.CallerRule{Kind: core.CallerSignInApproveForAPI},
		Versions:               core.OnlyV2ForAPI,
		Sight:                  core.SightOwnForAPI,
		Description:            "Approve or reject the displayed version of your run's plan with your current sign-in. Approval runs only rows sent with tick: true and skips rows that need an omitted change. If a value changed, the same run waits for review again without its previous lease.",
		Handler:                (&server{Server: s}).reviewGoingPlan,
		Resource:               "plan-review",
		Kind:                   core.KindSingletonForAPI,
		Body:                   core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: goingReviewInput{}},
		Scope:                  core.ScopeDeploymentForAPI,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []core.RouteAnswer{{Status: http.StatusForbidden}}},
		AuthorizeRequestKey:    (&server{Server: s}).authorizeGoingPlanKey,
		AuthorizeStoredSuccess: (&server{Server: s}).authorizeStoredGoingPlan,
		IDs:                    &core.IdRoute{Reason: "review changes only the signed-in person's run"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound},
			{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired},
			core.TransactionPastBoundRefusal, core.CommitPastBoundRefusal},
	}
})
