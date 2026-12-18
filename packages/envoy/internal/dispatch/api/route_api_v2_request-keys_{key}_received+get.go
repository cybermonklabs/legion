package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The row is served at /api/v1 too: the `dispatch` command and the page call /api/v1.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/request-keys/{key}/received", Auth: authAny,
		Read: readNoHistory, // Reads this process's count of the bodies its keyed layer reads now (receivingBodies), no row.
		Description: "How much of the body of the caller's own keyed request under {key} (its Idempotency-Key) " +
			"this Dispatch process has read so far: {received, length}, length the request's Content-Length " +
			"(-1 for none), of the newest active body under the key, since each attempt of a write sends its body again " +
			"under the same key. A client that holds an upload's attempt to a silence bound asks it while it " +
			"waits, since its connection takes the body into buffers that hold megabytes ahead of the line; a " +
			"number that grew is the upload still arriving. The count is this process's own and no other's. " +
			"EOF, a read error, Close, or the end of its request, if that comes first, removes that body's count, " +
			"even while a handler still runs. A key with no active body for this caller in this process " +
			"answers 404 KEY_NOT_RECEIVING. A key that is not valid answers 400 KEY_INVALID.",
		Handler:  s.getRequestKeyReceived,
		Resource: "received", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: requestKeyReceived{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, requestKeyMalformedRefusal, requestKeyNotReceivingRefusal},
	}
})
