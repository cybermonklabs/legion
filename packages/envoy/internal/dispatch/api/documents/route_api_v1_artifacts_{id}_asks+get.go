package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/asks",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "List a document's asks." +
		" The state query accepts all, open or answered. Omit it to select all states. The document must not " +
		"belong to an issue or to an agent conversation.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listDocumentAsks(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/artifacts/{id}/asks"),
	ID:           &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route lists the document's asks that existed then, each at its newest state event at or before the cut."},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: []displaymodel.ShapedAsk{}, Params: ArtifactAsksQuery{}},
	AbsentFields: asof.AskFields("/*"),
})
