package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-moves/assign", Auth: authAny, Versions: onlyV2,
		Description: "Record the current Sandbox of a session moved without a reservation. Only a verified service-account " +
			"token whose subject and issuer DISPATCH_SESSION_MOVE_CONSUMERS lists can record an assignment. " +
			"A retry with the same Sandbox and session returns the existing assignment without changing its time. " +
			"A Sandbox already reserved or assigned elsewhere is 409 ALREADY_ACTIONED.",
		Handler: s.assignSessionMove, Resource: "assign", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveAssignInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: sessionMoveConsumed{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, askInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveAssignedRefusal},
	}
})
