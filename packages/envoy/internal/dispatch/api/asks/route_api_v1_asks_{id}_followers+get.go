package asks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/{id}/followers",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "List the sessions an ask's answer and replies reach.",
	Handler:     askRoute((*askroutes.Routes).ListFollowers),
	Successor:   core.DeletedFor(http.MethodGet, "/asks/{id}?include=thread"),
	ID:          &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
	Read:        routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:       core.RouteShape{Status: http.StatusOK, Response: askroutes.AskFollowersRead{}},
})
