// Package requestkeys declares the reads of the caller's own request keys, the Idempotency-Keys that
// its writes carry.
package requestkeys

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("request-keys", routing.Policy{})

var Received = routing.Declare(Operations, routing.Operation[ReceivedInput, ReceivedAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/request-keys/{key}/received",
		Description: "How much of the body of the caller's own keyed request under {key} (its Idempotency-Key) " +
			"this Dispatch process has read so far: {received, length}, length the request's Content-Length " +
			"(-1 for none), of the newest active body under the key, since each attempt of a write sends its body again " +
			"under the same key. A client that holds an upload's attempt to a silence bound asks it while it " +
			"waits; a number that grew is the upload still arriving. The count is this process's own and no other's. " +
			"EOF, a read error, Close, an answer given before the body was read whole, or the end of its request, " +
			"whichever comes first, removes that body's count, even while a handler still runs. A key with no " +
			"active body for this caller in this process answers 404 KEY_NOT_RECEIVING. A key that is not valid " +
			"answers 400 KEY_INVALID.",
	},
	Policy: routing.Policy{
		Resource:      "received",
		Kind:          routing.KindReport,
		Versions:      routing.OnlyV2,
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightOwn,
		OnRequestPool: true,
		Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: []apicode.Refusal{
			{Condition: apicode.RequestKeyMalformed, Code: apicode.KeyInvalid},
			{Condition: apicode.RequestKeyNotReceiving, Code: apicode.KeyNotReceiving},
		},
	},
})

type ReceivedInput struct {
	routing.Chain
	Key string `path:"key"`
}

type ReceivedAnswer struct {
	CacheControl string `header:"Cache-Control" hidden:"true"`
	Body         RequestKeyReceived
}

type RequestKeyReceived struct {
	Received int64 `json:"received"`
	Length   int64 `json:"length"`
}
