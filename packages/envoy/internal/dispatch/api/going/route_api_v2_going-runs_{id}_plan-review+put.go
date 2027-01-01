package going

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/plan-review", Caller: core.CallerRule{Kind: core.CallerSignInApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightOwnForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerReadsGoingRunGrant},
		Description: "Approve or reject the displayed version of your run's plan with your current sign-in. Approval runs only rows sent with tick: true and skips rows that need an omitted change. If a value changed, the same run waits for review again without its previous lease.",
		Handler:     (&Server{Server: s}).reviewGoingPlan, Resource: "plan-review", Kind: core.KindSingletonForAPI,
		Body:                   core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: GoingReviewInput{}},
		Scope:                  core.ScopeDeploymentForAPI,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []core.RouteAnswer{{Status: http.StatusForbidden}}},
		AuthorizeRequestKey:    (&Server{Server: s}).authorizeGoingPlanKey,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredGoingPlan,
		IDs:                    &core.IdRoute{Reason: "review changes only the signed-in person's run"},
		Refusals: core.DocumentRefusals(core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			apicode.Refusal{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound},
			apicode.Refusal{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			apicode.Refusal{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			apicode.Refusal{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired},
			core.EnvoyUnreachableRefusal, documentkit.TransactionPastBoundRefusal, documentkit.CommitPastBoundRefusal),
	}
})
