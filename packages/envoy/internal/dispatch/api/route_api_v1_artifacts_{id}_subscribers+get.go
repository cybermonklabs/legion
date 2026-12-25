package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/subscribers",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Sessions subscribed to a document's topics whose proved registrations the authenticated caller can reach. A document that does not exist or whose project the caller cannot see is 404 ARTIFACT_NOT_FOUND.",
	Handler:     (*server).listArtifactSubscribers,
	Successor:   successorIs(http.MethodGet, "/artifacts/{id}/subscribers"),
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []subscriber{}},
})
