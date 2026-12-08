package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}",
	Auth:    authAny,
	Description: "Read a project document by slug or unambiguous filename." +
		" This route reads an artifact that belongs directly to the project, not to an issue. Dispatch " +
		"resolves the slug within the project named by key.",
	Handler:   (*server).getArtifact,
	Successor: deletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfDocumentAtACut},
	Shape:     routeShape{Status: http.StatusOK, Response: artifactRead{}, Params: asOfQuery{}},
})
