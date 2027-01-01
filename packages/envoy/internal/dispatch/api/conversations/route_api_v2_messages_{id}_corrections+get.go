package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/messages/{id}/corrections", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.AnswersAtACut(s.DeclaredRead("GET /api/v1/messages/{id}/history"), asOfCorrectionsAtACut("message", "MESSAGE_NOT_FOUND")),
		Description: "The bodies an edit or a delete of this message replaced, each with the actor that replaced it " +
			"and the time, beside the message's own deleted_at and deleted_by, null on " +
			"a message that stands. Read under GET /api/v2/messages/{id}'s rule: a credential without the person " +
			"scope reading a direct message names its session in session= (400 SESSION_REQUIRED, 403 " +
			"THREAD_FORBIDDEN, 403 ACTOR_SESSION_MISMATCH). A message nobody edited or deleted answers no item; a delete writes an item of its " +
			"own, so a message deleted with no edit lists one, and a deleted message answers the bodies empty. " + postCorrectionsText + " 404 MESSAGE_NOT_FOUND for an id no " +
			"message has.",
		Handler:  (&Server{Server: s}).listMessageCorrectionsV2,
		Resource: "corrections", Kind: core.KindLogForAPI, Position: correctionPosition,
		Query:        postCorrectionsV2Query{},
		List:         core.ListBoundsForAPI{Default: contracts.PostHistoryPageLimit, Max: contracts.PostHistoryPageLimit},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: postCorrectionsV2{}},
		IDs:          v2MessageIDs(),
		AbsentFields: []asof.AbsentField{},
		Refusals:     core.ListRefusals(core.PositionRefusal, conversationkit.MessageMissingRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal, core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal),
	}
})
