package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}/text",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "A project document's canonical markdown, whole-document token, version, unsettled and asks, by slug or unambiguous filename, as GET /api/v1/artifacts/{id}/text answers them with and without Dispatch-Asks: 1, and each ask block's state and answer in asks: version is the newest version whose stored markdown is that markdown, and " + UnsettledText + "; ?blocks=true carries its blocks beside them, from the one tree." +
		" The document belongs directly to the project, not to an issue.",
	Handler:   func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifactText(w, r) },
	Successor: core.DeletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}&include=text"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, WriteNote: core.DocsCompactionNote},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: documentkit.ArtifactText{}, Params: ArtifactTextQuery{},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: OutsideSchemaText{}}},
	},
	VariesOnAsks: true,
})
