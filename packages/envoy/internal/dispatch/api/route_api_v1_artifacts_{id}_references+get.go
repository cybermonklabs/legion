package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/references",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "Cross-references to and from a document." +
		" The outgoing list contains the artifact's visible mentions, including links written in its blocks. " +
		"An address in its text that leads to no item, or to one the caller cannot see, stays in the list by its kind and ID alone. " +
		"A block target keeps its own kind and ID. It has its document in artifact while the current document " +
		"contains that block. The referenced_by list includes each visible item or document that cites the " +
		"artifact or any current block of the artifact. It lists each source once, not the block in that " +
		"source that contains the link.",
	Handler:   (*server).getArtifactReferences,
	Successor: successorIs(http.MethodGet, "/artifacts/{id}/references"),
	ID:        &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: artifactReferencesRead{}},
})
