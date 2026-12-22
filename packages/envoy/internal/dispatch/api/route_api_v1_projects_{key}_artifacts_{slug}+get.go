package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}", ProjectOf: projectPathProject, DocumentOwner: DocumentOwnerProject, DocumentPath: DocumentOfProjectBySlug,
	Auth: authAny,
	Description: "Read a project document by slug or unambiguous filename. " + documentRetiredText +
		" A retired document is read here by its slug; a filename finds only a document the project still lists." +
		" This route reads an artifact that belongs directly to the project, not to an issue. Dispatch " +
		"resolves the slug within the project named by key.",
	Handler:   (*server).getArtifact,
	Successor: deletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfDocumentAtACut},
	Shape:     routeShape{Status: http.StatusOK, Response: artifactRead{}, Params: asOfQuery{}},
	// A document gives the id of an approval request's ask and no wording. A version's markdown,
	// an ask's block in it too, is a record: the restore's settlement writes a new version.
	AbsentFields: asof.DocumentFields(""),
})
