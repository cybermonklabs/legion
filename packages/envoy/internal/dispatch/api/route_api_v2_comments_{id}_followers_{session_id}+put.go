package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/comments/{id}/followers/{session_id}", Auth: authAny, Versions: onlyV2,
		Description: "Follow the comment thread a comment is in, so a person's later replies there reach the session: " +
			"rejoin a thread it left, or hear one it never wrote in. A session's own credential for itself, and a " +
			"credential holding the person scope for any session; a bearer that holds no person scope names its session " +
			"in actor, and acting on another session is 403 FOLLOWER_FORBIDDEN. Answers 200 the follower, since when the " +
			"thread reaches it; following a thread that reaches the session already answers the same and writes nothing. " +
			"A comment in an ask's thread is 409 ASK_THREAD: follow the ask. 409 COMMENT_THREAD_ROOTLESS for a thread " +
			"that reaches no root comment, 404 COMMENT_NOT_FOUND.",
		Handler:  s.followCommentThreadV2,
		Resource: "followers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.ThreadFollower{}},
		Scope: scopeProject, ProjectOf: projectPathComment, SessionPath: "session_id",
		IDs: v2CommentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, commentMissingRefusal, followerSessionBlankRefusal, followOfAnotherSessionRefusal,
			askThreadRefusal, threadRootlessRefusal,
		},
	}
})
