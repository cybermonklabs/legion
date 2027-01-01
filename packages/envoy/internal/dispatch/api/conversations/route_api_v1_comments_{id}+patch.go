package conversations

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var RoutePatchV1CommentsId = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPatch,
	Pattern: "/api/v1/comments/{id}",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Edit a comment's body: its author alone (403 NOT_AUTHOR). A session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing. The body it replaces is kept and GET /api/v1/comments/{id}/history reads it. The dashboard editor also sends blocks ([{id, from}], from in UTF-16 code units into the new body) and base_revision, the revision GET /api/v1/comments/{id}/blocks gave, so each block keeps its id; without them the ids follow the text. A comment of a closed issue is edited too, and a deleted one is 409 POST_DELETED." +
		fmt.Sprintf(" An edit that increases a margin record past %s or the entire document margin past %s ",
			docs.MaxMarginRecordSizeText(), docs.MaxMarginSizeText()) +
		"returns 413 CAP_EXCEEDED. If base_revision is stale or blocks is absent, block IDs follow the text " +
		"instead. blocks without base_revision returns 400 INVALID_COMMENT. At the current revision, a " +
		"nonexistent or repeated block ID, an offset outside body or an offset out of order returns the same " +
		"error and names the field. The successor is PATCH /api/v2/comments/{id}. It also returns 403 " +
		"NOT_AUTHOR for another author and returns 404 COMMENT_NOT_FOUND for a missing comment. words_revision " +
		"names the revision of the comment's words that the edit was made over. Where the comment has another one " +
		"now, the PATCH returns 409 NODE_CHANGED and writes nothing. That answer gives the comment's address in " +
		"node and the comment's words_revision now in current_words_revision. Without words_revision, the edit is " +
		"written over whatever the comment holds. base_revision refuses no edit. The answer gives the new " +
		"words_revision. PUT /api/v2/comments/{id}/body holds the edit to the body its editor read.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).editComment(arg0, arg1)
	},
	Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&Server{Server: s}).rereadEditedComment(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPatch, "/comments/{id}"),
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "comment", NotFound: apicode.NotFound},
	HidesRow:   core.MissingRowV1,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.EditedComment{}, Request: EditCommentInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.WordsChangedBody{}}},
	},
})
