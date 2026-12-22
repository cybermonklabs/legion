package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-moves/consume", Auth: authAny, Versions: onlyV2,
		Description: "Consume the session move reserved for a Sandbox uid, once: the answer names the session id the session " +
			"watch records on that Sandbox and the person whose box session reserved it, whom the Sandbox's owner must be. " +
			"Only a verified service-account token whose subject and issuer an entry of DISPATCH_SESSION_MOVE_CONSUMERS names " +
			"(the session watch) consumes one; while the setting lists any entry, an unlisted service-account token is " +
			"401 UNAUTHORIZED here as on every route, and every other caller with a credential, any broker token among them, " +
			"is 403 SESSION_MOVE_CONSUMER_REQUIRED before anything is read. A uid that no unexpired, unconsumed reservation " +
			"names, a second consume of it among them, is 404 SESSION_MOVE_NOT_FOUND.",
		Handler: s.consumeSessionMove, Resource: "consume", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: sessionMoveConsumed{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, askInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveUnheldRefusal},
	}
})
