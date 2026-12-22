package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-moves/assign", Auth: authAny, Versions: onlyV2,
		Description: "Record the next Sandbox for a session. Only a verified service-account token whose subject " +
			"and issuer DISPATCH_SESSION_MOVE_CONSUMERS lists can record an assignment. Send the generation from the watch's " +
			"record, not the report's send time. The person must match the recorded owner. Without a reservation or prior " +
			"assignment, Dispatch verifies the owner from the live Envoy registration or the authenticated record of a " +
			"stopped session. If Envoy cannot confirm the owner, retry. A retry of the current assignment returns it unchanged. " +
			"A different Sandbox requires a strictly later generation.",
		Handler: s.assignSessionMove, Resource: "assign", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveAssignInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: sessionMoveConsumed{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, askInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveAssignedRefusal,
			sessionMoveOwnerRefusal, sessionMoveStaleRefusal,
			{Condition: apicode.SessionMoveRegistrationNonPerson, Code: apicode.SessionMoveNonPerson},
			{Condition: apicode.SessionMoveRegistrationUnavailable, Code: apicode.EnvoyUnavailable},
		},
	}
})
