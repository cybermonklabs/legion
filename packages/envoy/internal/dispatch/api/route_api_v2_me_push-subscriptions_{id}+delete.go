package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerManagesPushSubscriptions},
		Method:     http.MethodDelete, Pattern: "/me/push-subscriptions/{id}", Caller: callerRule{Kind: callerBrowserSignIn},
		Sight:       sightOwn,
		Description: "Turn off push for this browser's subscription. The id is the endpoint's base64url SHA-256 digest. Another person's subscription is treated as not found.",
		Handler:     s.deletePushSubscription,
		Resource:    "push-subscriptions", Kind: kindItem, Key: "{id}",
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeSession,
		IDs:   &idRoute{Reason: "the whole SHA-256 digest of the endpoint, not a stored record's UUID"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.PushSubscriptionMissing, Code: apicode.PushSubscriptionNotFound},
		},
	}
})
