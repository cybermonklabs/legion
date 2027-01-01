package asks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Caller:      core.CallerRule{Kind: core.CallerFollowerForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Unfollow an ask (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one that now acts for another person unless it proves that session, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone).",
	Handler:     askRoute((*askroutes.Routes).Unfollow),
	Successor:   core.SuccessorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass:  core.ScopeProjectForAPI,
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
