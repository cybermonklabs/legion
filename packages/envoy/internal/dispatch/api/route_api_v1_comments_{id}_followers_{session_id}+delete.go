package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/comments/{id}/followers/{session_id}",
	Auth:        authAny,
	Description: "Leave the comment thread a comment is in, so a person's later replies there no longer reach the session, as a writer in the thread, of its document or of the issue's spec; a reply that mentions it still does, the holder of the issue's claim or route still gets every reply, and a later comment of it in the thread rejoins it (a credential holding the person scope for any session a message of the person's would reach; every other for its own session alone). A person's leave for a session that holds a Legion role of a project the person may not reach answers 204 and changes nothing, as a leave that changes nothing does; 503 ENVOY_UNAVAILABLE when the listener cannot answer. A comment in an ask's thread answers 409 ASK_THREAD: unfollow the ask.",
	Handler:     (*server).unfollowCommentThread,
	// No Successor: a merge on main added this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:      routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
