package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/me/push-subscriptions/{id}", Caller: routing.Caller{Kind: routing.CallerBrowserSignIn}, Versions: routing.OnlyV2,
		Sight:       routing.SightOwn,
		OwnerRules:  []ownerrule.Rule{store.OwnerManagesPushSubscriptions},
		Description: "Turn off push for this browser's subscription. The id is the endpoint's base64url SHA-256 digest. Another person's subscription is treated as not found.",
		Handler:     (&Server{Server: s}).deletePushSubscription,
		Resource:    "push-subscriptions", Kind: routing.KindItem, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		Scope:       routing.ScopeSession,
		GoingExempt: goingWritePushDevice,
		IDs:         &routing.IDRoute{Reason: "the whole SHA-256 digest of the endpoint, not a stored record's UUID"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.PushSubscriptionMissing, Code: apicode.PushSubscriptionNotFound},
		},
	}
})
