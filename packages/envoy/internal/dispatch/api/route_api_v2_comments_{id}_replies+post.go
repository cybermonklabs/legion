package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/comments/{id}/replies", Auth: authBearer, Versions: onlyV2,
		Description: "The mentioned session's answer to one delivery attempt of a comment, under a bearer " +
			"credential: the session names itself in actor when its credential proves none, and target names the " +
			"mention (required where the comment has several mentions, 400 MENTION_INPUT). A cookie caller, an " +
			"unauthorized session, or a body naming neither or both of body and error are 403 REPLY_FORBIDDEN. " +
			"A failed read of the mention is 500, never a refusal. A body is stored as a reply in the comment's " +
			"thread, its reply_to_block naming one block of comment {id} (not a part of an ask), and marks the " +
			"attempt sent; answers 201 the reply with ask_waiting_on and appends comment.answered. An attempt " +
			"already answered posts nothing and answers 200 the stored reply. An error marks the attempt failed " +
			"and answers 200 the attempt. 404 COMMENT_NOT_FOUND for an id no comment has, or an attempt the " +
			"mention does not have. " +
			replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + "\n\n" + deliveryCallbackDescription,
		Handler:  s.replyCommentV2,
		Resource: "replies", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: commentReplyInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: commentWriteResponse{},
			Also: []routeAnswer{
				{Status: http.StatusOK, Body: model.Comment{}},
				{Status: http.StatusOK, Body: model.CommentDelivery{}},
			},
		},
		Scope: scopeProject, ProjectOf: projectPathComment,
		IDs:    v2CommentIDs(),
		Reread: (*server).rereadCommentReply,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, commentMissingRefusal, replyNotRecipientRefusal, envoyUnreachableRefusal,
			mentionInvalidRefusal, commentInvalidRefusal, valuePastBoundRefusal, bodyDecisionBlockRefusal, postDeletedRefusal,
			targetMissingRefusal, quoteAmbiguousRefusal,
		},
	}
})
