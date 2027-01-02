package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/projects/{key}/artifacts/{slug}/blocks",
	Ended:        routing.EndedV1,
	Caller:       routing.Caller{Kind: routing.CallerSignedIn},
	Sight:        routing.SightPath,
	Description:  "A project document's blocks and tokens, by slug or unambiguous filename.",
	Handler:      func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifactBlocks(w, r) },
	Successor:    core.DeletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}&include=blocks"),
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: AsOfBlocksAtACut, WriteNote: core.DocsCompactionNote},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: []model.ArtifactBlock{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.BlockFields("/*"),
})
