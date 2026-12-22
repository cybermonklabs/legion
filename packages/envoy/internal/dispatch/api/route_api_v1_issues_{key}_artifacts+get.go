package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/artifacts", ProjectOf: projectPathIssue, DocumentPath: DocumentsOfIssueListed,
	Auth:        authAny,
	Description: "List an issue's documents and files. A deleted document is left out; include_deleted=true lists it too, with its deleted_at and deleted_by, and a value other than true or false is 400 INVALID_QUERY.",
	Handler:     (*server).listArtifacts,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/artifacts"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the documents and files that the issue held then, each with its name, its versions and its approval at the cut. " + asOfRemovedDocumentNotListed},
	Shape:       routeShape{Status: http.StatusOK, Response: []artifactRead{}, Params: issueArtifactsQuery{}},
	// A document gives the id of an approval request's ask and no wording. A version's markdown,
	// an ask's block in it too, is a record: the restore's settlement writes a new version.
	AbsentFields: asof.DocumentFields("/*"),
})
