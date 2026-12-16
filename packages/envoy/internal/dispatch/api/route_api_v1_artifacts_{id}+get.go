package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}",
	Auth:    authAny,
	Description: "Read a document's metadata and current version. " + documentRetiredText +
		" At a cut the header comes from the retirement record as it stood then. Writes of a retired document's " +
		"text are refused: 409 DECISIONS_ARE_NODES for an issue's decisions document and 409 DOCUMENT_RETIRED " +
		"for any other, and a refusal carries no such header. A rename writes only the name, and Dispatch " +
		"takes it. A deleted document is 410 ARTIFACT_DELETED, naming who deleted it and when. " +
		earlierPageCaller + " reads a deleted document " + earlierPageAsBefore + "; a caller that names no page build, " +
		"and a page that sends the capability, get the 410. GET /api/v1/artifacts/{id}/text answers a deleted document 410 to every caller." +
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
})
