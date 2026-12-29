package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/messages/{id}/corrections", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  s.declaredRead("GET /api/v1/messages/{id}/history"),
		Description: "The bodies an edit or a delete of this message replaced, each with the actor that replaced it " +
			"and the time, beside the message's own deleted_at and deleted_by, null on " +
			"a message that stands. Read under GET /api/v2/messages/{id}'s rule: a credential without the person " +
			"scope reading a direct message names its session in session= (400 SESSION_REQUIRED, 403 " +
			"THREAD_FORBIDDEN, 403 ACTOR_SESSION_MISMATCH). A message nobody edited or deleted answers no item; a delete writes an item of its " +
			"own, so a message deleted with no edit lists one, and a deleted message answers the bodies empty. " + postCorrectionsText + " 404 MESSAGE_NOT_FOUND for an id no " +
			"message has.",
		Handler:  s.listMessageCorrectionsV2,
		Resource: "corrections", Kind: kindLog, Position: correctionPosition,
		Query:       postCorrectionsV2Query{},
		List:        listBounds{Default: contracts.PostHistoryPageLimit, Max: contracts.PostHistoryPageLimit},
		Shape:       routeShape{Status: http.StatusOK, Response: postCorrectionsV2{}},
		IDs:         v2MessageIDs(),
		Refusals:    listRefusals(positionRefusal, messageMissingRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal, actingSessionMismatchRefusal, envoyUnreachableRefusal),
		RefusalForm: RefusalProblem,
	}
})
