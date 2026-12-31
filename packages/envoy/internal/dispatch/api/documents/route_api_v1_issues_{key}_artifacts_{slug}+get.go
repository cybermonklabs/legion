package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Read an issue document by slug or unambiguous filename. " + core.DocumentRetiredText +
		" A retired document is read here by its slug; a filename finds only a document the issue still lists." +
		" Dispatch resolves the slug of a document, file or image within the issue named by key.",
	Handler:      (*core.Server).GetArtifact,
	Successor:    core.DeletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}"),
	Read:         core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: core.AsOfDocumentAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: core.ArtifactRead{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.DocumentFields(""),
})
