package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/{id}/followers",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "List the sessions an ask's answer and replies reach.",
	Handler:     askRoute((*askroutes.Routes).ListFollowers),
	Successor:   deletedFor(http.MethodGet, "/asks/{id}?include=thread"),
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: askroutes.AskFollowersRead{}},
})
