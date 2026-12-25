package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:           http.MethodDelete,
	Pattern:          "/api/v1/artifacts/{id}",
	Auth:             authAny,
	Sight:            sightPath,
	Description:      artifactDeleteRouteDescription,
	Handler:          (*server).deleteArtifact,
	Successor:        successorIs(http.MethodDelete, "/artifacts/{id}"),
	WriteClass:       scopeProject,
	ID:               &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	OAuthScopes:      v2PersonScope,
	OAuthAlternative: documentDeleteRule,
	Shape:            routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
