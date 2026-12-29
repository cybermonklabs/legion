package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/comments/{id}/direct-replies", Caller: callerRule{Kind: callerBearer, Refusal: apicode.ReplyForbidden},
		Sight: sightPath,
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
		Handler:     s.answerDirectReply,
		GoingExempt: goingWriteNoToolYet,
		Delegates:   delegationDirectReply,
		Resource:    "direct-replies", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: directReplyInput{}},
		Query: commentRepliesV2Query{},
		Shape: routeShape{
			Status: http.StatusCreated, Response: commentWriteResponse{},
			Also: []routeAnswer{
				{Status: http.StatusOK, Body: commentReplyRead{}},
				{Status: http.StatusOK, Body: model.CommentDelivery{}},
				{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
			},
		},
		Scope:          scopeSession,
		IDs:            v2CommentIDs(),
		SessionOwnsKey: true,
		Reread:         (*server).rereadCommentReply,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, commentMissingRefusal, replyNotRecipientRefusal, envoyUnreachableRefusal,
			mentionInvalidRefusal, commentInvalidRefusal, valuePastBoundRefusal, bodyDecisionBlockRefusal, postDeletedRefusal, targetMissingRefusal,
			quoteAmbiguousRefusal, actingSessionMismatchRefusal, definitionAnswerLateRefusal,
			{Condition: apicode.DirectReplyToAnOwnedComment, Code: apicode.CommentNotDirect},
		},
	}
})
