package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/messages/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Delete an issue message: its author alone (403 NOT_AUTHOR). A session names itself in " +
			"actor where its credential proves none; a person's own credential - a browser cookie, or a personal token " +
			"holding the person scope - is that person and names nothing. The message keeps its row and its place in " +
			"its thread, and every read of it gives deleted_at and deleted_by and no body; the body it held is kept, " +
			"and GET /api/v2/messages/{id}/corrections reads the mark in its place. Each block is removed with its " +
			"excerpt cleared, and every send still pending is failed, 'ended by the post's delete', which says nothing " +
			"of whether its frame had already reached the session. A send its own sender moves while the delete is " +
			"being written is 409 DELETE_CONTENDED with Retry-After: 1 and nothing written: send the delete again " +
			"under a new Idempotency-Key, since the key keeps this 409. A message of a closed issue is deleted too. A " +
			"message of a conversation with no issue is 409 NOT_AN_ISSUE_MESSAGE, and a second delete is 409 " +
			"POST_DELETED. Answers the message as the delete leaves it and appends message.deleted. 404 " +
			"MESSAGE_NOT_FOUND for an id no message has and, before every rule above, for a message the caller may not " +
			"read: one of a project it does not read, or a message of a conversation with no issue that the " +
			"conversation's rule does not let it read.",
		Going:    goingapi.Declared{Row: "Delete", Example: "delete the message I posted by mistake"},
		Handler:  (&Server{Server: s}).deleteMessageV2,
		Resource: "messages", Kind: core.KindItemForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.Message{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathMessageForAPI, HidesRow: conversationkit.MissingMessageV2,
		IDs: v2MessageIDs(),
		Reread: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: apiMoveServer}).rereadMessage(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, conversationkit.MessageMissingRefusal, core.NotAuthorRefusal, correctionOfDirectRefusal, core.PostDeletedRefusal,
			deleteRacedSendRefusal,
		},
	}
})
