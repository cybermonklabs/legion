package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/changes",
	Auth:    authAny,
	Description: "What changed between two stored versions of one document, ?from=<n>&to=<m>: " +
		"{artifact_id, from, to, decision_only, unchanged, sections, blocks}, " + artifactChangesText +
		" from and to must be positive, at most 2147483647 (the largest version number the store holds), " +
		"and from below to (400 INVALID_VERSION); a version the document does not have is 404 NOT_FOUND, " +
		"and a file or an image 400 NOT_DOCUMENT. Both version numbers are checked for existence first, " +
		"from before to. Then each version, from before to, must store Markdown: recorded empty Markdown " +
		"is valid; a version that stores a file is 400 NOT_DOCUMENT naming the version, without a " +
		"file-store read. A version with no Markdown, no bytes and no hash keeps the file-store refusal: " +
		"500 FILE_MISSING with a file store, or 503 FILE_STORE_UNAVAILABLE when no file store is configured. " +
		"Neither non-Markdown row is compared as empty text.",
	Handler:   (*server).getArtifactChanges,
	Successor: successorIs(http.MethodGet, "/artifacts/{id}/changes"),
	ID:        &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: artifactChanges{}, Params: artifactChangesQuery{},
	},
})
