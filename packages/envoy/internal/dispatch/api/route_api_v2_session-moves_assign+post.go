package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-moves/assign", Auth: authAny, Versions: onlyV2,
		Description: "Record the next Sandbox for a session with a consumed move. Only a verified service-account " +
			"token whose subject and issuer DISPATCH_SESSION_MOVE_CONSUMERS lists can record an assignment. " +
			"Send the generation from the watch's record, not the report's send time. The person must match Dispatch's recorded owner. " +
			"A retry with the same current Sandbox, session, person and generation returns the assignment unchanged. " +
			"An older generation, a different or missing owner, or a Sandbox already reserved or assigned differently is 409 ALREADY_ACTIONED.",
		Handler: s.assignSessionMove, Resource: "assign", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveAssignInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: sessionMoveConsumed{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, askInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveAssignedRefusal, sessionMoveOwnerRefusal, sessionMoveStaleRefusal},
	}
})
