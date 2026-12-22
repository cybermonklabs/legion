package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-moves/consume", Auth: authAny, Versions: onlyV2,
		Description: "Consume a live session move reservation for a Sandbox uid and return the session id and its owner, " +
			"which the session watch records on that Sandbox. A retry for the current Sandbox returns its assignment without changing it. " +
			"Only a verified service-account token whose subject and issuer an entry of DISPATCH_SESSION_MOVE_CONSUMERS names " +
			"(the session watch) consumes one; while the setting lists any entry, an unlisted service-account token is " +
			"401 UNAUTHORIZED here as on every route, and every other caller with a credential, any broker token among them, " +
			"is 403 SESSION_MOVE_CONSUMER_REQUIRED before anything is read. An absent reservation or one that expired without " +
			"being consumed is 404 SESSION_MOVE_NOT_FOUND. A superseded assignment or a conflicting owner is 409 ALREADY_ACTIONED.",
		Handler: s.consumeSessionMove, Resource: "consume", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: sessionMoveConsumed{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, askInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveUnheldRefusal, sessionMoveOwnerRefusal, sessionMoveStaleRefusal},
	}
})
