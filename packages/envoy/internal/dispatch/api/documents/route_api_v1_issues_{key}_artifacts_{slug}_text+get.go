package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/artifacts/{slug}/text",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "An issue document's canonical markdown, whole-document token, version, unsettled and asks, by slug or unambiguous filename, as GET /api/v1/artifacts/{id}/text answers them with and without Dispatch-Asks: 1, and each ask block's state and answer in asks: version is the newest version whose stored markdown is that markdown, and " + core.UnsettledText + "; ?blocks=true carries its blocks beside them, from the one tree.",
	Handler:     (*core.Server).GetArtifactText,
	Successor:   core.DeletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}&include=text"),
	Read:        core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI, WriteNote: core.DocsCompactionNote},
	Judge:       &core.JudgeAdmission{Slug: "spec"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.ArtifactText{}, Params: core.ArtifactTextQuery{},
		Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.OutsideSchemaText{}}},
	},
	VariesOnAsks: true,
})
