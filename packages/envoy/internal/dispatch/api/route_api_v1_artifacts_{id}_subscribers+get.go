package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/subscribers",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Sessions subscribed to a document's topics, and each session with an open unsubscribe request on the document that Envoy still knows, for every authenticated caller that sees the document's project; a document that does not exist, or is of a project the caller does not see, is 404 ARTIFACT_NOT_FOUND.",
	Handler:     (*server).listArtifactSubscribers,
	Successor:   successorIs(http.MethodGet, "/artifacts/{id}/subscribers"),
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []subscriber{}},
})
