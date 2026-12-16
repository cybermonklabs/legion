package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The row is served at /api/v2 alone, where the plugin calls it: no released client calls a /api/v1
// path of it, and /api/v1 is deprecated.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries/{attempt}/write-receipts", Auth: authBearer, Versions: onlyV2,
		Description: "The accepting session records positive native transcript evidence of the attempt, independently " +
			"of acceptance, queue success and the attempt's outcome. Under a bearer credential, the session naming " +
			"itself in actor: a cookie caller, another session and an attempt this session did not accept are 403 " +
			"ACCEPT_FORBIDDEN. Answers 200 the attempt and the message's stored body with write_receipt=written and " +
			"written_at; a repeat keeps the first timestamp. A stored reply, host failure or withdrawal remains " +
			"authoritative and answers answered=true; on an attempt a Stop withdrew, the receipt leaves the withdrawal, " +
			"state and write_receipt_expired_at as they stand. A pending attempt keeps its state and claim for the " +
			"delivery sender to settle; a late receipt may correct only an unresolved native-write outcome to sent, " +
			"Dispatch's own expiry (write_receipt_expired_at) among them, and clears that expiry. A missing message or " +
			"attempt, including an attempt outside 1..2147483647, is 404 MESSAGE_NOT_FOUND.",
		Handler:  s.writtenDelivery,
		Resource: "write-receipts", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: acceptedDelivery{}},
		Scope: scopeSession, IDs: v2MessageIDs(),
		NoCommand: "The plugin confirms the transcript write of a Send it accepted.",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, messageMissingRefusal,
			{Condition: apicode.WriteReceiptNotTheAccepter, Code: apicode.AcceptForbidden}},
	}
})
