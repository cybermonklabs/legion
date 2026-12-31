package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/comments",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "List a document's comments. The answer carries an ETag, which moves for every write the list shows, a delivery attempt that appends no event included; If-None-Match answers 304." +
		" The list includes suggestions. The document must not belong to an issue or to an agent " +
		"conversation.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listArtifactComments(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/artifacts/{id}/comments"),
	ID:           &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:         core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: core.AsOfCommentListAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: []displaymodel.ShapedComment{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.CommentFields("/*"),
})
