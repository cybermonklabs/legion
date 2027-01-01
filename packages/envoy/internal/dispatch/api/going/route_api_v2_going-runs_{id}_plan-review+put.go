package going

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/plan-review", Caller: routing.Caller{Kind: routing.CallerSignInApprove}, Versions: routing.OnlyV2,
		Sight:       routing.SightOwn,
		OwnerRules:  []ownerrule.Rule{store.OwnerReadsGoingRunGrant},
		Description: "Approve or reject the displayed version of your run's plan with your current sign-in. Approval runs only rows sent with tick: true and skips rows that need an omitted change. If a value changed, the same run waits for review again without its previous lease.",
		Handler:     (&Server{Server: s}).reviewGoingPlan, Resource: "plan-review", Kind: routing.KindSingleton,
		Body:                   routing.RequestBody{Kind: routing.BodyJSON, Type: GoingReviewInput{}},
		Scope:                  routing.ScopeDeployment,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []routing.StatusBody{{Status: http.StatusForbidden}}},
		AuthorizeRequestKey:    (&Server{Server: s}).authorizeGoingPlanKey,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredGoingPlan,
		IDs:                    &routing.IDRoute{Reason: "review changes only the signed-in person's run"},
		Refusals: core.DocumentRefusals(core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			apicode.Refusal{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound},
			apicode.Refusal{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput},
			apicode.Refusal{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged},
			apicode.Refusal{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired},
			core.EnvoyUnreachableRefusal, documentkit.TransactionPastBoundRefusal, documentkit.CommitPastBoundRefusal),
	}
})
