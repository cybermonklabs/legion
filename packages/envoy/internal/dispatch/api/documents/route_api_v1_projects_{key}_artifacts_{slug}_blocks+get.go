package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/projects/{key}/artifacts/{slug}/blocks",
	Caller:       core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:        core.SightPathForAPI,
	Description:  "A project document's blocks and tokens, by slug or unambiguous filename.",
	Handler:      (*core.Server).GetArtifactBlocks,
	Successor:    core.DeletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}&include=blocks"),
	Read:         core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: core.AsOfBlocksAtACut, WriteNote: core.DocsCompactionNote},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: []model.ArtifactBlock{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.BlockFields("/*"),
})
