package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Read a project document by slug or unambiguous filename. " + DocumentRetiredText +
		" A retired document is read here by its slug; a filename finds only a document the project still lists." +
		" This route reads an artifact that belongs directly to the project, not to an issue. Dispatch " +
		"resolves the slug within the project named by key.",
	Handler:      func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifact(w, r) },
	Successor:    core.DeletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}"),
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: AsOfDocumentAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: documentkit.ArtifactRead{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.DocumentFields(""),
})
