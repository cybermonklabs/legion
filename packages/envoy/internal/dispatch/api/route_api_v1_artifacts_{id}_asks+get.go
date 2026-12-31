package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/asks",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "List a document's asks." +
		" The state query accepts all, open or answered. Omit it to select all states. The document must not " +
		"belong to an issue or to an agent conversation.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).listDocumentAsks(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/artifacts/{id}/asks"),
	ID:           &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:         core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route lists the document's asks that existed then, each at its newest state event at or before the cut."},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: []displaymodel.ShapedAsk{}, Params: documents.ArtifactAsksQuery{}},
	AbsentFields: asof.AskFields("/*"),
})
