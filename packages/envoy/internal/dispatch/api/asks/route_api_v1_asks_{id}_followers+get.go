package asks

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/{id}/followers",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "List the sessions an ask's answer and replies reach.",
	Handler:     askRoute((*askroutes.Routes).ListFollowers),
	Successor:   core.DeletedFor(http.MethodGet, "/asks/{id}?include=thread"),
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	Read:        core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:       core.RouteShape{Status: http.StatusOK, Response: askroutes.AskFollowersRead{}},
})
