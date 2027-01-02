// Package pushsubscriptions declares the operations on the push subscriptions of a signed-in person's browsers.
package pushsubscriptions

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("push-subscriptions", routing.Policy{
	Resource: "push-subscriptions", Key: "{id}", Versions: routing.OnlyV2,
})

const ownDevice = "a signed-in browser's own push subscription, which it makes and ends itself and no agent's command does"

var Create = routing.Declare(Operations, routing.Operation[CreateInput, CreateAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/me/push-subscriptions",
		DefaultStatus: http.StatusOK,
		Description: "Turn on push for this browser's endpoint. The request's Origin names the address where the browser subscribed. " +
			fmt.Sprintf("The endpoint must be on an allowed push service. The device label may have at most %d characters. ", contracts.PushDeviceLabelMaxRunes) +
			"If the caller already has 20 subscriptions, remove the other device with the oldest last success. " +
			"The answer's id is the base64url SHA-256 digest of the endpoint.",
	},
	Policy: routing.Policy{
		Kind:        routing.KindCollection,
		Caller:      routing.Caller{Kind: routing.CallerBrowserSignIn},
		Sight:       routing.SightOwn,
		Scope:       routing.ScopeSession,
		OwnerRules:  []ownerrule.Rule{ownerrule.ManagesPushSubscriptions},
		GoingExempt: ownDevice,
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.PushOriginMissing, Code: apicode.OriginRefused},
			{Condition: apicode.PushDisabled, Code: apicode.PushOff},
			{Condition: apicode.PushDestinationRefused, Code: apicode.PushEndpointRefused},
			{Condition: apicode.PushDeviceLabelTooLong, Code: apicode.InvalidBody},
			{Condition: apicode.PushBodyInput, Code: apicode.InvalidBody},
		},
	},
})

var End = routing.Declare(Operations, routing.Operation[EndInput, EndAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodDelete,
		Path:          "/me/push-subscriptions/{id}",
		DefaultStatus: http.StatusNoContent,
		Description:   "Turn off push for this browser's subscription. The id is the endpoint's base64url SHA-256 digest. Another person's subscription is treated as not found.",
	},
	Policy: routing.Policy{
		Kind:        routing.KindItem,
		Caller:      routing.Caller{Kind: routing.CallerBrowserSignIn},
		Sight:       routing.SightOwn,
		Scope:       routing.ScopeSession,
		OwnerRules:  []ownerrule.Rule{ownerrule.ManagesPushSubscriptions},
		GoingExempt: ownDevice,
		IDs:         &routing.IDRoute{Reason: "the whole SHA-256 digest of the endpoint, not a stored record's UUID"},
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.PushSubscriptionMissing, Code: apicode.PushSubscriptionNotFound},
		},
	},
})

type CreateInput struct {
	routing.Chain
	Body PostPushSubscriptionBody
}

type CreateAnswer struct{ Body PushSubscriptionRegistration }

type EndInput struct {
	routing.Chain
	ID string `path:"id"`
}

type EndAnswer struct{}

type PostPushSubscriptionBody struct {
	Endpoint    string               `json:"endpoint" required:"true"`
	Keys        PushSubscriptionKeys `json:"keys" required:"true"`
	DeviceLabel string               `json:"device_label"`
}

type PushSubscriptionKeys struct {
	P256dh string `json:"p256dh" required:"true"`
	Auth   string `json:"auth" required:"true"`
}

type PushSubscriptionRegistration struct {
	ID string `json:"id"`
}
