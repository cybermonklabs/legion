package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/comments/{id}/followers/{session_id}",
	Caller:      callerRule{Kind: callerOwnSession, Refusal: apicode.FollowerForbidden},
	OwnerRules:  []store.OwnerRule{store.OwnerSessionProject},
	Description: "Leave the comment thread a comment is in, so a person's later replies there no longer reach the session, as a writer in the thread, of its document or of the issue's spec; a reply that mentions it still does, the holder of the issue's claim or route still gets every reply, and a later comment of it in the thread rejoins it (a credential holding the person scope for any session; every other for its own session alone). A comment in an ask's thread answers 409 ASK_THREAD: unfollow the ask.",
	Handler:     (*server).unfollowCommentThread,
	// No Successor: a merge on main added this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:      routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
