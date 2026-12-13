package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/comments/{id}/reopen",
	Auth:    authAny,
	Description: "Reopen a resolved comment thread, whatever resolution it holds. The reopen records the writer: a session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing. The answer is the comment as the reopen left it, with previous beside it: the thread's resolution {resolved, resolved_by, resolved_at} when the reopen took the comment's lock. The command bar's undo of a resolve makes the reopen conditional by an in-process condition on the request's context, never a body member: the thread must still hold the resolution the turn left, as the comment's read answers resolved_at, when the reopen takes the comment's lock, else 409 COMMENT_CHANGED, nothing written (500 GOING_CONDITION_MISSING for such a write back carrying no condition)." +
		" To reopen a thread, name its root comment, not a reply or a comment in an ask thread.",
	Handler:    (*server).reopenComment,
	Successor:  successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:      routeShape{Status: http.StatusOK, Response: resolvedComment{}, Request: actorInput{}, OptionalRequest: true},
})
