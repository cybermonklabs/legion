package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const PermanentArtifactRemovalDescription = "\n\nPermanent removal deletes the artifact row. " +
	"Dispatch keeps the room state row marked removed so a process that missed the removal can read it. " +
	"It creates no restorable delete mark."

var RouteDeleteV1ArtifactsId = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}",
	Caller:      core.CallerRule{Kind: core.CallerArtifactDeleteForAPI},
	Sight:       core.SightPathForAPI,
	Description: ArtifactDeleteRouteDescription + PermanentArtifactRemovalDescription,
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).deleteArtifact(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodDelete, "/artifacts/{id}"),
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
