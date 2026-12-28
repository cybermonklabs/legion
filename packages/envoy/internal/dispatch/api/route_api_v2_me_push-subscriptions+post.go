package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerManagesPushSubscriptions},
		Method:     http.MethodPost, Pattern: "/me/push-subscriptions", Caller: callerRule{Kind: callerBrowserSignIn},
		Sight: sightOwn,
		Description: "Turn on push for this browser's endpoint. The request's Origin names the address where the browser subscribed. " +
			fmt.Sprintf("The endpoint must be on an allowed push service. The device label may have at most %d characters. ", contracts.PushDeviceLabelMaxRunes) +
			"If the caller already has 20 subscriptions, remove the other device with the oldest last success. " +
			"The answer's id is the base64url SHA-256 digest of the endpoint.",
		Handler:  s.postPushSubscription,
		Resource: "push-subscriptions", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: postPushSubscriptionBody{}},
		Shape: routeShape{Status: http.StatusOK, Response: pushSubscriptionRegistration{}},
		Scope: scopeSession,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.PushOriginMissing, Code: apicode.OriginRefused},
			{Condition: apicode.PushDisabled, Code: apicode.PushOff},
			{Condition: apicode.PushDestinationRefused, Code: apicode.PushEndpointRefused},
			{Condition: apicode.PushDeviceLabelTooLong, Code: apicode.InvalidBody},
			{Condition: apicode.PushBodyInput, Code: apicode.InvalidBody},
		},
	}
})
