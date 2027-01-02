package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const PermanentArtifactRemovalDescription = "\n\nPermanent removal deletes the artifact row. " +
	"Dispatch keeps the room state row marked removed so a process that missed the removal can read it. " +
	"It creates no restorable delete mark."

var RouteDeleteV1ArtifactsId = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}",
	Caller:      routing.Caller{Kind: routing.CallerArtifactDelete},
	Sight:       routing.SightPath,
	Description: ArtifactDeleteRouteDescription + PermanentArtifactRemovalDescription,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).deleteArtifact(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodDelete, "/artifacts/{id}"),
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
