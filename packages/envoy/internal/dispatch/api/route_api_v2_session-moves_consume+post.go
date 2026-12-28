package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-moves/consume", Caller: callerRule{Kind: callerSessionMoveConsumer}, Versions: onlyV2,
		Sight: sightOpenOnly,
		Description: "Consume a live session move reservation for a Sandbox uid. Send the expected session id and owner label or full login. " +
			"Dispatch checks both against the reservation before consuming it. A retry for the current Sandbox returns the assignment unchanged. " +
			"Only a verified service-account token whose subject and issuer an entry of DISPATCH_SESSION_MOVE_CONSUMERS names " +
			"(the session watch) consumes one. An unlisted verified service-account token gets 401 UNAUTHORIZED, even with the list empty. " +
			"Other authenticated callers get 403 SESSION_MOVE_CONSUMER_REQUIRED (a restricted member gets 403 RESTRICTED_MEMBER) before the reservation is read. An absent reservation or one that expired without " +
			"being consumed is 404 SESSION_MOVE_NOT_FOUND. A mismatched session or owner is 403 NOT_AUTHOR. A reservation or assignment superseded by a later assignment is 409 ALREADY_ACTIONED.",
		Handler: s.consumeSessionMove, Resource: "consume", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveConsumeInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: sessionMoveConsumed{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, askInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveUnheldRefusal,
			sessionMoveOwnerRefusal, sessionMoveStaleRefusal,
			{Condition: apicode.SessionMoveSessionMismatch, Code: apicode.NotAuthor},
		},
	}
})
