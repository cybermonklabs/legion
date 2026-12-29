package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/me/push-subscriptions", Caller: callerRule{Kind: callerBrowserSignIn},
		Going: goingapi.Declared{LeftOut: "a push subscription belongs to the browser that made it"},
		Sight: sightOwn,
		Description: "Turn on push for this browser's endpoint. The request's Origin names the address where the browser subscribed. " +
			fmt.Sprintf("The endpoint must be on an allowed push service. The device label may have at most %d characters. ", contracts.PushDeviceLabelMaxRunes) +
			"If the caller already has 20 subscriptions, remove the other device with the oldest last success. " +
			"The answer's id is the base64url SHA-256 digest of the endpoint.",
		Handler:  s.postPushSubscription,
		Resource: "push-subscriptions", Kind: kindCollection, Key: "{id}",
		Body:        requestBody{Kind: bodyJSON, Type: postPushSubscriptionBody{}},
		Shape:       routeShape{Status: http.StatusOK, Response: pushSubscriptionRegistration{}},
		Scope:       scopeSession,
		GoingExempt: goingWritePushDevice,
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
