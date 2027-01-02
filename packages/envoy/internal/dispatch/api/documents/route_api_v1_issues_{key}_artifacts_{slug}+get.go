package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}",
	Ended:   routing.EndedV1,
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Read an issue document by slug or unambiguous filename. " + DocumentRetiredText +
		" A retired document is read here by its slug; a filename finds only a document the issue still lists." +
		" Dispatch resolves the slug of a document, file or image within the issue named by key.",
	Handler:      func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifact(w, r) },
	Successor:    core.DeletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}"),
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: AsOfDocumentAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: documentkit.ArtifactRead{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.DocumentFields(""),
})
