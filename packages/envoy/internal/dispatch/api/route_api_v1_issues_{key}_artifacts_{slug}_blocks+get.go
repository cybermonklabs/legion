package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}/blocks", ProjectOf: projectPathIssue, DocumentOwner: DocumentOwnerIssue,
	Auth:         authAny,
	Sight:        sightPath,
	Description:  "An issue document's blocks and tokens, by slug or unambiguous filename.",
	Handler:      (*server).getArtifactBlocks,
	Successor:    deletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}&include=blocks"),
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfBlocksAtACut, WriteNote: docsCompactionNote},
	Shape:        routeShape{Status: http.StatusOK, Response: []model.ArtifactBlock{}, Params: asOfQuery{}},
	AbsentFields: asof.BlockFields("/*"),
})
