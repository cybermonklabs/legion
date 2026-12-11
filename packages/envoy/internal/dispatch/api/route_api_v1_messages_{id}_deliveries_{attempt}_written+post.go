package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/{id}/deliveries/{attempt}/written",
	Auth:        authBearer,
	Description: "The accepting session confirms positive native transcript evidence, independently of acceptance, queue success and the attempt's outcome. Answers 200 the attempt and stored body with write_receipt=written and written_at; repeats preserve the original timestamp. A stored reply, host failure or withdrawal remains authoritative and answers answered=true; on an attempt a Stop withdrew, the receipt leaves the withdrawal, state and write_receipt_expired_at as they stand. A pending attempt keeps its state and claim for the delivery sender to settle; a late receipt may correct only an unresolved native-write outcome to sent, Dispatch's own expiry (write_receipt_expired_at) among them, and clears that expiry. Without an Authorization header, the handler answers 403 ACCEPT_FORBIDDEN before it decodes the JSON body. With a valid Idempotency-Key and no valid sign-in, the keyed layer answers such a request 401 NO_IDENTITY before the handler runs. With a valid Idempotency-Key and a sign-in cookie, the keyed layer can fingerprint the body before the handler's 403. Dispatch may read and discard a refused request's body. A missing message or attempt, including an attempt outside 1..2147483647, is 404 MESSAGE_NOT_FOUND. Another session or an unaccepted attempt is 403 ACCEPT_FORBIDDEN.",
	Handler:     (*server).writtenDelivery,
	WriteClass:  scopeSession,
	ID:          &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: acceptedDelivery{}, Request: actorInput{},
	},
})
