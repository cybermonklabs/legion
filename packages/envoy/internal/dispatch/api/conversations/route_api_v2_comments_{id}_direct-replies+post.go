package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/comments/{id}/direct-replies", Caller: core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.ReplyForbidden, Answers: routing.AnswersWithWords},
		Sight: core.SightPathForAPI,
		Description: "A session's answer to one attempt of a post of a direct conversation, the id a direct post's " +
			"frame names in delivery.comment_id: actor, the answering session, attempt, the frame's delivery.attempt, " +
			"and exactly one of body, an answer, and error, a report that the session could not take the delivery; " +
			"target, the attempt's, is optional, and reply_to_block, quote and occurrence quote the post as the " +
			"comment reply route takes them. Answers 201 the stored reply, a post of the same conversation " +
			"(direct_session_id), appending comment.answered; 200 the first reply, marked duplicate, to a repeat; and " +
			"200 the attempt, marked failed, to an error. Once the attempt is answered, ?follow_up=true posts other " +
			"text as the session's follow-up under its first reply. command_outcome is taken from the session that " +
			"took an accepted command post. The answer goes to the conversation alone: one that names mentions is 400 " +
			"MENTION_INPUT and stores nothing. The route checks no project: a direct conversation holds " +
			"none. 403 REPLY_FORBIDDEN to a session the attempt is not for, and to a caller with no agent credential; " +
			"404 COMMENT_NOT_FOUND for an id no comment has, or an attempt the post does not have; 400 " +
			"COMMENT_NOT_DIRECT for a comment an issue or a document owns, which its message names the comment reply " +
			"route of the request's version for: POST /api/v1/comments/{id}/reply or POST /api/v2/comments/{id}/replies. " +
			"The broker's delegated token answers under the operation direct-reply, as the attempt's session, the " +
			"role's live holder or the replier of an attempt kept for the role, with no error, command_outcome or " +
			"follow_up. A process of a build that has no such route answers it as no route. " + definitionAnswerDescription,
		Handler:     (&Server{Server: s}).answerDirectReply,
		GoingExempt: core.GoingWriteNoToolYet,
		Delegation:  core.DelegationDirectReplyForAPI,
		Resource:    "direct-replies", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: DirectReplyInput{}},
		Query: commentRepliesV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.CommentWriteResponse{},
			Also: []core.RouteAnswer{
				{Status: http.StatusOK, Body: core.CommentReplyRead{}},
				{Status: http.StatusOK, Body: model.CommentDelivery{}},
				{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
			},
		},
		Scope:          core.ScopeSessionForAPI,
		IDs:            V2CommentIDs(),
		SessionOwnsKey: true,
		Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: s}).rereadCommentReply(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, CommentMissingRefusal, replyNotRecipientRefusal, core.EnvoyUnreachableRefusal,
			conversationkit.MentionInvalidRefusal, conversationkit.CommentInvalidRefusal, core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal, core.PostDeletedRefusal, core.TargetMissingRefusal,
			core.QuoteAmbiguousRefusal, core.ActingSessionMismatchRefusal, definitionLateRefusal,
			{Condition: apicode.DirectReplyToAnOwnedComment, Code: apicode.CommentNotDirect},
		},
	}
})
