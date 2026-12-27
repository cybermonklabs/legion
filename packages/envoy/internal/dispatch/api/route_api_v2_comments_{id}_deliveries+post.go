package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/comments/{id}/deliveries", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Retry delivering one of a comment's mentions: a new attempt in the mode delivery " +
			"names (btw, aside or steer) to the target, one of the comment's mentions, which a comment of several " +
			"mentions must name; another mode, no target on a comment of several mentions, and a target that is none of " +
			"its mentions are 400 MENTION_INPUT. A bearer names its session in actor. A post of a direct conversation " +
			"is retried by a person or by its session, and a carried post that no session owns by a person alone: " +
			"another session is 403 THREAD_FORBIDDEN. A Retry in another mode of a pending attempt that names a session " +
			"settles that attempt failed and opens one of its own, sent under the key of the post, its target and that " +
			"mode. Answers 201 the attempt as the relay settled it within a second, or pending; a comment with no " +
			"mentions is 404 COMMENT_NOT_FOUND, as is an id no comment has.",
		Handler:  s.createCommentDeliveryV2,
		Resource: "deliveries", Kind: kindCollection, Key: "{attempt}",
		Body:  requestBody{Kind: bodyJSON, Type: createCommentDeliveryInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: model.CommentDelivery{}},
		Scope: scopeProject, ProjectOf: projectPathComment,
		IDs:      v2CommentIDs(),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, commentMissingRefusal, mentionInvalidRefusal, postDeletedRefusal, directThreadOutsideRefusal},
	}
})
