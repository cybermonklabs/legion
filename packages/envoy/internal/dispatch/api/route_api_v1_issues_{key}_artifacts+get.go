package api

import (
	"net/http"
)

const issueArtifactsV1Path = "/api/v1/issues/{key}/artifacts"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     issueArtifactsV1Path,
	Auth:        authAny,
	Description: "List an issue's documents and files. A deleted document is left out; include_deleted=true lists it too, with its deleted_at and deleted_by, and a value other than true or false is 400 INVALID_QUERY.",
	Handler:     (*server).listArtifacts,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/artifacts"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the documents and files that the issue held then, each with its name, its versions and its approval at the cut. " + asOfRemovedDocumentNotListed},
	Shape:       routeShape{Status: http.StatusOK, Response: []artifactRead{}, Params: issueArtifactsQuery{}},
})
