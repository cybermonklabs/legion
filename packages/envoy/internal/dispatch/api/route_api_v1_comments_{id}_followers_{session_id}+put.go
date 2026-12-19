package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/comments/{id}/followers/{session_id}",
	Auth:        authAny,
	Description: "Follow the comment thread a comment is in, so a person's later replies there reach the session: rejoin a thread it left, or hear one it never wrote in (a credential holding the person scope for any session a message of the person's would reach; every other for its own session alone). A person's follow of a session that holds a Legion role of a project the person may not reach is 400 FOLLOWER_INPUT with the text such a message fails with (no live session and the id), and writes nothing; 503 ENVOY_UNAVAILABLE when the listener cannot answer. A comment in an ask's thread answers 409 ASK_THREAD: follow the ask.",
	Handler:     (*server).followCommentThread,
	// No Successor: a merge on main added this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:      routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
