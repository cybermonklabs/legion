package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-moves/assign", Caller: callerRule{Kind: callerSessionMoveConsumer}, Versions: onlyV2,
		Sight: sightOpenOnly,
		Description: "Record the next Sandbox for a session. The token's service-account subject and issuer must match " +
			"an entry in DISPATCH_SESSION_MOVE_CONSUMERS. Use the generation from the watch record, not the request time. " +
			"A different Sandbox requires a strictly later generation. For a regular move without a reservation or " +
			"assignment, Dispatch verifies the recorded owner in Envoy. " +
			"Set legacy_source_sandbox_uid only for a stopped legacy source, and send the canonical full login. " +
			"Only the configured central watch can assign a legacy move. The stopped registration must be untagged " +
			"and keyless, or have a key for the configured legacy service. A source session that still has an Envoy " +
			"registration (live, unresponsive or gone but not yet removed) is refused with 409 SESSION_MOVE_SOURCE_REGISTERED; " +
			"repeat the assignment once the listener removes it. " +
			"A legacy receipt includes both Sandbox UIDs and the generation, with prior_registration only for a " +
			"keyed legacy service. " +
			"An exact retry of the current legacy assignment returns the stored receipt without reading Envoy.",
		Handler: s.assignSessionMove, Resource: "assign", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveAssignInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: sessionMoveAssigned{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, askInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveAssignedRefusal,
			sessionMoveOwnerRefusal, sessionMoveStaleRefusal,
			{Condition: apicode.SessionMoveRegistrationNonPerson, Code: apicode.SessionMoveNonPerson},
			{Condition: apicode.SessionMoveRegistrationUnsupported, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveRegistrationUnavailable, Code: apicode.EnvoyUnavailable},
			{Condition: apicode.SessionMoveLegacyWatchRequired, Code: apicode.SessionMoveConsumerRequired},
			{Condition: apicode.SessionMoveLegacyRegistryUnavailable, Code: apicode.EnvoyUnavailable},
			{Condition: apicode.SessionMoveLegacySourceRegistered, Code: apicode.SessionMoveSourceRegistered},
			{Condition: apicode.SessionMoveLegacyRegistrationConflict, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveLegacyBoxReserved, Code: apicode.AlreadyActioned},
		},
	}
})
