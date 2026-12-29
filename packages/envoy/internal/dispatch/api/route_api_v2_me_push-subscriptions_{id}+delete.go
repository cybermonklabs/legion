package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/me/push-subscriptions/{id}", Caller: callerRule{Kind: callerBrowserSignIn},
		Going:       goingapi.Declared{LeftOut: "a push subscription belongs to the browser that made it"},
		Sight:       sightOwn,
		Description: "Turn off push for this browser's subscription. The id is the endpoint's base64url SHA-256 digest. Another person's subscription is treated as not found.",
		Handler:     s.deletePushSubscription,
		Resource:    "push-subscriptions", Kind: kindItem, Key: "{id}",
		Shape:       routeShape{Status: http.StatusNoContent},
		Scope:       scopeSession,
		GoingExempt: goingWritePushDevice,
		IDs:         &idRoute{Reason: "the whole SHA-256 digest of the endpoint, not a stored record's UUID"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.PushSubscriptionMissing, Code: apicode.PushSubscriptionNotFound},
		},
	}
})
