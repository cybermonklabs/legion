package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Read a project document by slug or unambiguous filename. " + core.DocumentRetiredText +
		" A retired document is read here by its slug; a filename finds only a document the project still lists." +
		" This route reads an artifact that belongs directly to the project, not to an issue. Dispatch " +
		"resolves the slug within the project named by key.",
	Handler:      (*core.Server).GetArtifact,
	Successor:    core.DeletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}"),
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: core.AsOfDocumentAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: core.ArtifactRead{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.DocumentFields(""),
})
