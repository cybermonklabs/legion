package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/comments/{id}/deliveries", Auth: authAny, Versions: onlyV2,
		Description: "Retry delivering one of a comment's mentions: a new attempt in the mode delivery " +
			"names (btw, aside or steer) to the target, one of the comment's mentions, which a comment of several " +
			"mentions must name; another mode, no target on a comment of several mentions, and a target that is none of " +
			"its mentions are 400 MENTION_INPUT. A bearer names its session in actor. Normally answers 201 the attempt " +
			"as its send settled, or still pending where it waits behind an earlier event of the comment's owner, " +
			"or where Dispatch could not read whether it must; a comment with no mentions is 404 COMMENT_NOT_FOUND, " +
			"as is an id no comment has. If the call's context ends or the caller's document-work bound " +
			"expires before the attempt commits, no new attempt is stored and the response is 503 DOC_SERVICE_UNAVAILABLE; a slot " +
			"refusal retains 503 SERVICE_BUSY. After attempt commit, a recognized server bound instead returns 201 with the stored " +
			"attempt. An unsent attempt remains pending for the delivery sweep; interrupted settlement finishes " +
			"in the background.",
		Handler:  s.createCommentDeliveryV2,
		Resource: "deliveries", Kind: kindCollection, Key: "{attempt}",
		Body:  requestBody{Kind: bodyJSON, Type: createCommentDeliveryInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: model.CommentDelivery{}},
		Scope: scopeProject, ProjectOf: projectPathComment,
		IDs:      v2CommentIDs(),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, commentMissingRefusal, mentionInvalidRefusal, postDeletedRefusal},
	}
})
