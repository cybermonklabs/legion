package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPatch,
	Pattern:     "/api/v1/comments/{id}",
	Auth:        authAny,
	Description: "Edit a comment's body: its author alone (403 NOT_AUTHOR). A session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing. The body it replaces is kept and GET /api/v1/comments/{id}/history reads it. base_revision is the comment's revision the editor read, the revision GET /api/v1/comments/{id}/blocks gave: an edit whose base_revision is not the comment's current revision is 409 COMMENT_CHANGED, whose message names the current revision, and writes nothing, so of two saves made at one revision only the first is written. An edit with no base_revision is taken whatever the revision. The dashboard editor also sends blocks ([{id, from}], from in UTF-16 code units into the new body) with base_revision, so each block keeps its id; without them the ids follow the text. A comment of a closed issue is edited too, and a deleted one is 409 POST_DELETED.",
	Handler:     (*server).editComment,
	Successor:   successorIs(http.MethodPatch, "/comments/{id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusOK, Response: shapedComment{}, Request: editCommentInput{}},
})
