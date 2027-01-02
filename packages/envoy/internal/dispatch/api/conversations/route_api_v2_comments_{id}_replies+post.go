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
		Going: goingapi.Declared{LeftOut: "only a session of its own may reply in a comment thread"},

		Method: http.MethodPost, Pattern: "/comments/{id}/replies", Caller: routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.ReplyForbidden}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "The mentioned session's answer to one delivery attempt of a comment, " +
			"under a bearer credential: the session names itself in actor, and the " +
			"attempt, of the mention target names (required where the comment has several mentions, 400 " +
			"MENTION_INPUT), must be that session's own; a cookie caller, an attempt that is not that session's own and " +
			"a body naming neither or both of body and error are 403 REPLY_FORBIDDEN. For a mention of a role " +
			"(role:<name>), the role's live holder, as the Envoy listener names it, may answer the attempt too; for a " +
			"mention of a session (session:<id>), so may a session the listener names as having replaced the " +
			"attempt's session, which it handed that session's unread messages. A listener that does not answer is " +
			"503 ENVOY_UNAVAILABLE, and a failed read of the mention is 500, never a " +
			"refusal. A body is stored as a reply in " +
			"the comment's thread, its reply_to_block naming one block of the comment it answers, and marks the attempt " +
			"sent; answers 201 the reply with ask_waiting_on, and appends comment.answered. An attempt already answered " +
			"posts nothing and answers 200 the stored reply, marked duplicate; with follow_up=true it posts the body " +
			"as the session's follow-up under that reply. command_outcome is taken from the session that took an " +
			"accepted command post. An error marks the attempt failed and answers 200 the " +
			"attempt. An answer to a post of a direct conversation goes to that conversation alone: one that names " +
			"mentions is 400 MENTION_INPUT and stores nothing. " +
			"404 COMMENT_NOT_FOUND for an id no comment has, or an attempt the mention does not have. " +
			definitionAnswerDescription + " " +
			core.CommentQuoteDescription(),
		Handler:  (&Server{Server: s}).replyCommentV2,
		Resource: "replies", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: CommentReplyInput{}},
		Query: commentRepliesV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.CommentWriteResponse{},
			Also: []core.RouteAnswer{
				{Status: http.StatusOK, Body: core.CommentReplyRead{}},
				{Status: http.StatusOK, Body: model.CommentDelivery{}},
				{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
			},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment,
		IDs: V2CommentIDs(),
		Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: s}).rereadCommentReply(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, commentDocumentMissingRefusal, replyNotRecipientRefusal, core.EnvoyUnreachableRefusal,
			conversationkit.MentionInvalidRefusal, conversationkit.CommentInvalidRefusal, core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal, core.PostDeletedRefusal,
			core.TargetMissingRefusal, core.QuoteAmbiguousRefusal, definitionLateRefusal,
		},
		Delegation: routing.DelegationCommentReply,
	}
})
