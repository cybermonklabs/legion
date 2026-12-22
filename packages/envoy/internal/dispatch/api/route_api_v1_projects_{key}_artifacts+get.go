package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts", ProjectOf: projectPathProject, DocumentPath: DocumentsOfProject,
	Auth: authAny,
	Description: "List a project's documents." +
		"\n\n" +
		"List the project's non-primary artifacts. Use ?unlinked=true to restrict the list to artifacts with " +
		"no issue. A deleted document is left out; include_deleted=true lists it too, with its deleted_at and " +
		"deleted_by, beside unlinked=true or without it, and a value other than true or false is 400 INVALID_QUERY.",
	Handler:   (*server).listProjectArtifacts,
	Successor: successorIs(http.MethodGet, "/projects/{key}/artifacts"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the documents that the project held then, each with its name, its versions and its approval at the cut. " + asOfRemovedDocumentNotListed},
	Shape: routeShape{
		Status: http.StatusOK, Response: []artifactRead{}, Params: projectArtifactsQuery{},
	},
	// A document gives the id of an approval request's ask and no wording. A version's markdown,
	// an ask's block in it too, is a record: the restore's settlement writes a new version.
	AbsentFields: asof.DocumentFields("/*"),
})
