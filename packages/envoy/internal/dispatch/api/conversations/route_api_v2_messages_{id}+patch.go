package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/messages/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Edit an issue message's body: its author alone (403 NOT_AUTHOR). A session names " +
			"itself in actor where its credential proves none; a person's own credential - a browser cookie, or a " +
			"personal token holding the person scope - is that person and names nothing, as the comment edit reads it. " +
			"The body it replaces is kept and GET /api/v2/messages/{id}/corrections reads it; the block ids follow the " +
			"text. A message of a closed issue is edited too. A message " +
			"of a conversation with no issue is 409 NOT_AN_ISSUE_MESSAGE, and a deleted message 409 POST_DELETED. " +
			"Answers the message and appends message.edited. 400 INVALID_MESSAGE for an empty body, 400 CAP_EXCEEDED " +
			"past a bound. 404 MESSAGE_NOT_FOUND for an id no message has and, before every rule above, for a message " +
			"the caller may not read: one of a project it does not read, or a message of a conversation with no issue " +
			"that the conversation's rule does not let it read.",
		Going:    goingapi.Declared{Row: "Edit", Words: map[string]string{"body": "message"}, Example: "fix my last message: the release is on Tuesday"},
		Handler:  (&Server{Server: s}).editMessageV2,
		Resource: "messages", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: EditMessageInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.Message{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathMessage, HidesRow: conversationkit.MissingMessageV2,
		IDs: v2MessageIDs(),
		Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: s}).rereadMessage(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, conversationkit.MessageMissingRefusal, core.NotAuthorRefusal, correctionOfDirectRefusal, conversationkit.MessageInvalidRefusal,
			core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal, core.PostDeletedRefusal,
		},
	}
})
