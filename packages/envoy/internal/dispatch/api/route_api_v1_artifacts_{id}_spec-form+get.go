package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/spec-form",
	Auth:        authAny,
	Description: "Read the form of The Spec in one version of a document, with no side effect: ?version=N, or the latest settled version. " + specFormReadText,
	Handler:     (*server).getArtifactSpecForm,
	Successor:   successorIs(http.MethodGet, "/artifacts/{id}/spec-form"),
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: specFormRead{}, Params: specFormQuery{},
	},
})
