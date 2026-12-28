package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerManagesSessionMoves},
		Method:     http.MethodPost, Pattern: "/session-moves/assign", Caller: callerRule{Kind: callerSessionMoveConsumer}, Versions: onlyV2,
		Sight: sightOpenOnly,
		Description: "Record the next Sandbox for a session. Only a verified service-account token whose subject " +
			"and issuer DISPATCH_SESSION_MOVE_CONSUMERS lists can record an assignment. Send the generation from the watch's " +
			"record, not the report's send time. The person must match the recorded owner. Without a reservation or prior " +
			"assignment, Dispatch verifies the owner from the live Envoy registration or the authenticated record of a " +
			"stopped session. If Envoy cannot confirm the owner, retry after 503 ENVOY_UNAVAILABLE. A confirmed registration " +
			"that is neither a person nor a service is a final 403 NOT_AUTHOR, not the service-only 403 SESSION_MOVE_NON_PERSON. " +
			"A retry of the current assignment returns it unchanged. " +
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
			{Condition: apicode.SessionMoveRegistrationUnsupported, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveRegistrationUnavailable, Code: apicode.EnvoyUnavailable},
		},
	}
})
