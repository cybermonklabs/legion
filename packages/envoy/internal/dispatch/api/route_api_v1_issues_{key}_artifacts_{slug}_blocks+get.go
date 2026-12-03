package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/artifacts/{slug}/blocks",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerAsOfShadows, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerLookupDocumentBlockAnchors, store.OwnerLookupOpenApprovalAsks, store.OwnerLookupOwnerWindows, store.OwnerReferenceRows, store.OwnerSessionProject},
	Description: "An issue document's blocks and tokens, by slug or unambiguous filename.",
	Handler:     (*server).getArtifactBlocks,
	Successor:   deletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}&include=blocks"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfBlocksAtACut, WriteNote: docsCompactionNote},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.ArtifactBlock{}, Params: asOfQuery{}},
})
