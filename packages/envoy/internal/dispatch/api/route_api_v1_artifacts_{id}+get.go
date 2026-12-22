package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}", ProjectOf: projectPathArtifact, DocumentPath: DocumentByID,
	Auth: authAny,
	Description: "Read a document's metadata and current version. " + documentRetiredText +
		" At a cut the header comes from the retirement record as it stood then. Writes of a retired document's " +
		"text are refused: 409 DECISIONS_ARE_NODES for an issue's decisions document and 409 DOCUMENT_RETIRED " +
		"for any other, and a refusal carries no such header. A rename writes only the name, and Dispatch " +
		"takes it." +
		"\n\n" +
		"This route returns the artifact's metadata and its versions.\n\n" +
		"Artifact reads and lists, including issue and reference reads, report size for each version. Version " +
		"write responses and events also give size. It is the byte count of a file, image or stored Markdown. " +
		"Metadata reads use the row's length without rendering the Markdown or reading document history.",
	Handler:   (*server).getArtifact,
	Successor: successorIs(http.MethodGet, "/artifacts/{id}"),
	// The {id} is an artifact, looked for among every document and file, as a whole artifact id
	// is. The read goes through loadArtifact, which answers ARTIFACT_NOT_FOUND.
	ID:    &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfDocumentAtACut},
	Shape: routeShape{Status: http.StatusOK, Response: artifactRead{}, Params: asOfQuery{}},
	// A document gives the id of an approval request's ask and no wording. A version's markdown,
	// an ask's block in it too, is a record: the restore's settlement writes a new version.
	AbsentFields: asof.DocumentFields(""),
})
