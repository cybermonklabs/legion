package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}", ProjectOf: projectPathIssue, DocumentOwner: DocumentOwnerIssue, DocumentPath: DocumentOfIssueBySlug,
	Auth: authAny,
	Description: "Read an issue document by slug or unambiguous filename. " + documentRetiredText +
		" A retired document is read here by its slug; a filename finds only a document the issue still lists." +
		" Dispatch resolves the slug of a document, file or image within the issue named by key.",
	Handler:   (*server).getArtifact,
	Successor: deletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfDocumentAtACut},
	Shape:     routeShape{Status: http.StatusOK, Response: artifactRead{}, Params: asOfQuery{}},
	// A document gives the id of an approval request's ask and no wording. A version's markdown,
	// an ask's block in it too, is a record: the restore's settlement writes a new version.
	AbsentFields: asof.DocumentFields(""),
})
