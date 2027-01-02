package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/{id}/followers",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "List the sessions that follow an ask, which its answer and replies reach. A session that the caller may not see is left out, and they reach it all the same.",
	Handler:     askRoute((*askroutes.Routes).ListFollowers),
	Successor:   core.DeletedFor(http.MethodGet, "/asks/{id}?include=thread"),
	ID:          &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
	Read:        routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:       core.RouteShape{Status: http.StatusOK, Response: askroutes.AskFollowersRead{}},
})
