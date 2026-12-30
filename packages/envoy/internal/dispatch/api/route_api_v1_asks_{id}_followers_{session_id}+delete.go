package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routeDeleteV1AsksIdFollowersSessionId = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Caller:      core.CallerRule{Kind: core.CallerFollowerForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Unfollow an ask (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one a secrets-broker token proved last for another person, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone). " + followerRemoveScope,
	OwnerRules:  []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Handler:     askRoute((*askroutes.Routes).Unfollow),
	Successor:   core.SuccessorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass:  core.ScopeProjectForAPI,
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
