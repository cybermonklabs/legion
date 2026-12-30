package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePatchV1CommentsId = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPatch,
	Pattern:    "/api/v1/comments/{id}",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Edit a comment's body: its author alone (403 NOT_AUTHOR). A session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing. The body it replaces is kept and GET /api/v1/comments/{id}/history reads it. The dashboard editor also sends blocks ([{id, from}], from in UTF-16 code units into the new body) and base_revision, the revision GET /api/v1/comments/{id}/blocks gave, so each block keeps its id; without them the ids follow the text. A comment of a closed issue is edited too, and a deleted one is 409 POST_DELETED." +
		fmt.Sprintf(" An edit that increases a margin record past %s or the entire document margin past %s ",
			docs.MaxMarginRecordSizeText(), docs.MaxMarginSizeText()) +
		"returns 413 CAP_EXCEEDED. If base_revision is stale or blocks is absent, block IDs follow the text " +
		"instead. blocks without base_revision returns 400 INVALID_COMMENT. At the current revision, a " +
		"nonexistent or repeated block ID, an offset outside body or an offset out of order returns the same " +
		"error and names the field. The successor is PATCH /api/v2/comments/{id}. It also returns 403 " +
		"NOT_AUTHOR for another author and returns 404 COMMENT_NOT_FOUND for a missing comment. This PATCH " +
		"holds the edit to no revision: it writes over whatever the comment holds. PUT " +
		"/api/v2/comments/{id}/body holds the edit to the body its editor read.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).editComment(arg0, arg1)
	},
	Reread: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&server{Server: apiMoveServer}).rereadComment(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPatch, "/comments/{id}"),
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "comment", NotFound: apicode.NotFound},
	HidesRow:   core.MissingRowV1,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: displaymodel.ShapedComment{}, Request: editCommentInput{}},
})
