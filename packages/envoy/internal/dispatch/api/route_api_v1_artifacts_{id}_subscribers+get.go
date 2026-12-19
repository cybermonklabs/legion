package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/subscribers",
	Auth:        authAny,
	Description: "Sessions subscribed to a document's topics, for every authenticated caller that sees the document's project, but no session that holds a Legion role of a project the caller does not see, or that the listener's Legion agent registry names an agent of one, a stopped agent's included; a document that does not exist, or is of a project the caller does not see, is 404 ARTIFACT_NOT_FOUND.",
	Handler:     (*server).listArtifactSubscribers,
	Successor:   successorIs(http.MethodGet, "/artifacts/{id}/subscribers"),
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []subscriber{}},
})
