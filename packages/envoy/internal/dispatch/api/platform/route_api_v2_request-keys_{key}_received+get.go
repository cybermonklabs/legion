package platform

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/request-keys/{key}/received", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2, Sight: routing.SightOwn, OnRequestPool: true, RunsNoStatement: true,
		Read: core.ReadNoHistory,
		Description: "How much of the body of the caller's own keyed request under {key} (its Idempotency-Key) " +
			"this Dispatch process has read so far: {received, length}, length the request's Content-Length " +
			"(-1 for none), of the newest active body under the key, since each attempt of a write sends its body again " +
			"under the same key. A client that holds an upload's attempt to a silence bound asks it while it " +
			"waits; a number that grew is the upload still arriving. The count is this process's own and no other's. " +
			"EOF, a read error, Close, an answer given before the body was read whole, or the end of its request, " +
			"whichever comes first, removes that body's count, even while a handler still runs. A key with no " +
			"active body for this caller in this process answers 404 KEY_NOT_RECEIVING. A key that is not valid " +
			"answers 400 KEY_INVALID.",
		Handler:  (&Server{Server: s}).getRequestKeyReceived,
		Resource: "received", Kind: routing.KindReport,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: requestKeyReceived{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, requestKeyMalformedRefusal, requestKeyNotReceivingRefusal},
	}
})
