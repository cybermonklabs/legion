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
			"(-1 for none), of the newest body under the key, since each attempt of a write sends its body again " +
			"under the same key. A client that holds an upload's attempt to a silence bound asks it while it " +
			"waits, since its connection takes the body into buffers that hold megabytes ahead of the line; a " +
			"number that grew is the upload still arriving. The count is this process's own and no other's, " +
			"and may be complete while the handler still runs. 404 KEY_NOT_RECEIVING once the keyed " +
			"request has completed or ended, before it began, under another caller's key, or where another " +
			"process reads it; 400 KEY_INVALID for a key that is not one.",
		Handler:  s.getRequestKeyReceived,
		Resource: "received", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: requestKeyReceived{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, requestKeyMalformedRefusal, requestKeyNotReceivingRefusal},
	}
})
