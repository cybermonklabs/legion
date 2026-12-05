package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/references",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerLookupAskEditEvents, store.OwnerLookupBlockRefsBySource, store.OwnerLookupOpenApprovalAsks},
	Description: "Cross-references to and from a document.",
	Handler:     (*server).getArtifactReferences,
	Successor:   successorIs(http.MethodGet, "/artifacts/{id}/references"),
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.ArtifactReferences{}},
})
