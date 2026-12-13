package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/references",
	Auth:    authAny,
	Description: "Cross-references to and from a document." +
		" The outgoing list contains the artifact's visible mentions, including links written in its blocks. " +
		"A block target keeps its own kind and ID. It has its document in artifact while the current document " +
		"contains that block. The referenced_by list includes each visible item or document that cites the " +
		"artifact or any current block of the artifact. It lists each source once, not the block in that " +
		"source that contains the link. Each item of referenced_by carries ref, its dispatch:// reference (an " +
		"ask or a comment of a project document under that document), absent for an item that has none, such as " +
		"a message of no issue. An image's answer carries screenshots too: each check result whose screenshots " +
		"name the image, a result recorded on its issue or one whose check is that issue's, that the caller may " +
		"see, newest first, each {result_id, issue_key, check_issue_key, check_block_id, ref, screenshot}, ref the " +
		"dispatch:// reference of the check block and screenshot the image as the result names it; [] where none " +
		"does. A result is listed only where the caller may see the issue it was recorded on and its check's " +
		"document, as an item citing the document is listed, and, for a credential that names one project, only " +
		"where neither that issue nor the check's issue is in a private project the credential does not name. It " +
		"is absent on any other kind, which no result names. A file or an image a delete took is answered as it " +
		"was live.",
	Handler:   (*server).getArtifactReferences,
	Successor: successorIs(http.MethodGet, "/artifacts/{id}/references"),
	ID:        &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: model.ArtifactReferences{}},
})
