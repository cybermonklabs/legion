package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const permanentArtifactRemovalDescription = "\n\nPermanent removal deletes the artifact row. " +
	"Dispatch keeps the room state row marked removed so a process that missed the removal can read it. " +
	"It creates no restorable delete mark."

var routeDeleteV1ArtifactsId = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}",
	Caller:      callerRule{Kind: callerArtifactDelete},
	Sight:       sightPath,
	Description: artifactDeleteRouteDescription + permanentArtifactRemovalDescription,
	Handler:     (*server).deleteArtifact,
	Successor:   successorIs(http.MethodDelete, "/artifacts/{id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
