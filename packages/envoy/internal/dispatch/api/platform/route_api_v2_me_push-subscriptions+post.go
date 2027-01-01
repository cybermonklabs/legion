package platform

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/me/push-subscriptions", Caller: core.CallerRule{Kind: core.CallerBrowserSignInForAPI}, Versions: core.OnlyV2ForAPI,
		Going:      goingapi.Declared{LeftOut: "a push subscription belongs to the browser that made it"},
		Sight:      core.SightOwnForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerManagesPushSubscriptions},
		Description: "Turn on push for this browser's endpoint. The request's Origin names the address where the browser subscribed. " +
			fmt.Sprintf("The endpoint must be on an allowed push service. The device label may have at most %d characters. ", contracts.PushDeviceLabelMaxRunes) +
			"If the caller already has 20 subscriptions, remove the other device with the oldest last success. " +
			"The answer's id is the base64url SHA-256 digest of the endpoint.",
		Handler:  (&Server{Server: s}).postPushSubscription,
		Resource: "push-subscriptions", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: postPushSubscriptionBody{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: pushSubscriptionRegistration{}},
		Scope: core.ScopeSessionForAPI,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.PushOriginMissing, Code: apicode.OriginRefused},
			{Condition: apicode.PushDisabled, Code: apicode.PushOff},
			{Condition: apicode.PushDestinationRefused, Code: apicode.PushEndpointRefused},
			{Condition: apicode.PushDeviceLabelTooLong, Code: apicode.InvalidBody},
			{Condition: apicode.PushBodyInput, Code: apicode.InvalidBody},
		},
	}
})
