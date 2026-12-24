package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}", ProjectOf: projectPathProject, DocumentOwner: DocumentOwnerProject,
	Auth:  authAny,
	Sight: sightPath,
	Description: "Read a project document by slug or unambiguous filename. " + documentRetiredText +
		" A retired document is read here by its slug; a filename finds only a document the project still lists." +
		" This route reads an artifact that belongs directly to the project, not to an issue. Dispatch " +
		"resolves the slug within the project named by key.",
	Handler:      (*server).getArtifact,
	Successor:    deletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}"),
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfDocumentAtACut},
	Shape:        routeShape{Status: http.StatusOK, Response: artifactRead{}, Params: asOfQuery{}},
	AbsentFields: asof.DocumentFields(""),
})
