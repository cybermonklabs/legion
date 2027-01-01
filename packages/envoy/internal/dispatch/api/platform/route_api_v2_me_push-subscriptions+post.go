package platform

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/me/push-subscriptions", Caller: routing.Caller{Kind: routing.CallerBrowserSignIn}, Versions: routing.OnlyV2,
		Sight:      routing.SightOwn,
		OwnerRules: []ownerrule.Rule{store.OwnerManagesPushSubscriptions},
		Description: "Turn on push for this browser's endpoint. The request's Origin names the address where the browser subscribed. " +
			fmt.Sprintf("The endpoint must be on an allowed push service. The device label may have at most %d characters. ", contracts.PushDeviceLabelMaxRunes) +
			"If the caller already has 20 subscriptions, remove the other device with the oldest last success. " +
			"The answer's id is the base64url SHA-256 digest of the endpoint.",
		Handler:  (&Server{Server: s}).postPushSubscription,
		Resource: "push-subscriptions", Kind: routing.KindCollection, Key: "{id}",
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: postPushSubscriptionBody{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: pushSubscriptionRegistration{}},
		Scope:       routing.ScopeSession,
		GoingExempt: goingWritePushDevice,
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
