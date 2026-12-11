package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}",
	Auth:    authAny,
	Description: "Read an issue document by slug or unambiguous filename. " + documentRetiredText +
		" A retired document is read here by its slug; a filename finds only a document the issue still lists." +
		" Dispatch resolves the slug of a document, file or image within the issue named by key.",
	Handler:   (*server).getArtifact,
	Successor: deletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfDocumentAtACut + " " + asOfClientRefusalAtACut},
	Shape:     routeShape{Status: http.StatusOK, Response: artifactRead{}, Params: asOfQuery{}},
})
