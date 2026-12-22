package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}/blocks", ProjectOf: projectPathProject, DocumentOwner: DocumentOwnerProject, DocumentPath: DocumentOfProjectBySlug,
	Auth:        authAny,
	Description: "A project document's blocks and tokens, by slug or unambiguous filename.",
	Handler:     (*server).getArtifactBlocks,
	Successor:   deletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}&include=blocks"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfBlocksAtACut, WriteNote: docsCompactionNote},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.ArtifactBlock{}, Params: asOfQuery{}},
	// A document gives the id of an approval request's ask and no wording. A version's markdown,
	// an ask's block in it too, is a record: the restore's settlement writes a new version.
	AbsentFields: asof.BlockFields("/*"),
})
