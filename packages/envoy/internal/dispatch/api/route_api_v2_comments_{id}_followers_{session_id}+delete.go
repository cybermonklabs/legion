package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/comments/{id}/followers/{session_id}", Auth: authAny, Versions: onlyV2,
		Description: "Leave the comment thread a comment is in, so a person's later replies there no longer reach the " +
			"session, as a writer in the thread, of its document or of the issue's spec; a reply that mentions it still " +
			"does, the holder of the issue's claim or route still gets every reply, and a later comment of it in the " +
			"thread rejoins it. A session's own credential for itself, and a credential holding the person scope for any " +
			"session; a bearer that holds no person scope names its session in actor, and acting on another session is " +
			"403 FOLLOWER_FORBIDDEN. 204, also for a session whose leave stands. A comment in an ask's thread is 409 " +
			"ASK_THREAD: unfollow the ask. 409 COMMENT_THREAD_ROOTLESS for a thread that reaches no root comment, 404 " +
			"COMMENT_NOT_FOUND.",
		Handler:  s.unfollowCommentThreadV2,
		Resource: "followers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathComment, SessionPath: "session_id",
		IDs: v2CommentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, commentMissingRefusal, followerSessionBlankRefusal, followOfAnotherSessionRefusal,
			askThreadRefusal, threadRootlessRefusal,
		},
	}
})
