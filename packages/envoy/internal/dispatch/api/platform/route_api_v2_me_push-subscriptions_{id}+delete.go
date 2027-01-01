package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/me/push-subscriptions/{id}", Caller: core.CallerRule{Kind: core.CallerBrowserSignInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightOwnForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerManagesPushSubscriptions},
		Description: "Turn off push for this browser's subscription. The id is the endpoint's base64url SHA-256 digest. Another person's subscription is treated as not found.",
		Handler:     (&Server{Server: s}).deletePushSubscription,
		Resource:    "push-subscriptions", Kind: core.KindItemForAPI, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		Scope:       core.ScopeSessionForAPI,
		GoingExempt: goingWritePushDevice,
		IDs:         &core.IdRoute{Reason: "the whole SHA-256 digest of the endpoint, not a stored record's UUID"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.PushSubscriptionMissing, Code: apicode.PushSubscriptionNotFound},
		},
	}
})
