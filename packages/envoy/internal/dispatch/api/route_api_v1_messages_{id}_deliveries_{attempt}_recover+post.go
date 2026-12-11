package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/{id}/deliveries/{attempt}/recover",
	Auth:        authBearer,
	Description: "Read only the calling session's existing user-turn acceptance; never accept an unaccepted attempt. Answers 200 the attempt and stored body, including answered=true for a stored reply, host failure or withdrawal, without changing legacy receipt metadata. Freshness and latest-attempt checks do not apply to that existing acceptance. Without an Authorization header, the handler answers 403 ACCEPT_FORBIDDEN before it decodes the JSON body. With a valid Idempotency-Key and no valid sign-in, the keyed layer answers such a request 401 NO_IDENTITY before the handler runs. With a valid Idempotency-Key and a sign-in cookie, the keyed layer can fingerprint the body before the handler's 403. Dispatch may read and discard a refused request's body. A missing message or attempt, including an attempt outside 1..2147483647, is 404 MESSAGE_NOT_FOUND. Another session's attempt is 403 ACCEPT_FORBIDDEN. No stored acceptance of this attempt by this session is 409 RECOVER_NO_ACCEPTANCE; another accepted attempt of this message is 409 ACCEPT_ALREADY_ACCEPTED. The acceptance's original eligibility checks still apply: 409 ACCEPT_NOT_DIRECT for an indirect message, ACCEPT_NOT_WRITTEN_BY_PERSON for a nonperson author, ACCEPT_WRITTEN_BY_AGENT for an agent acting for a person, ACCEPT_NOT_ASIDE_OR_STEER for another delivery mode. A server predating this endpoint returns 404 and writes nothing.",
	Handler:     (*server).recoverDelivery,
	WriteClass:  scopeSession,
	ID:          &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: acceptedDelivery{}, Request: actorInput{},
	},
})
