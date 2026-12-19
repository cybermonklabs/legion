package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/asks/{id}/followers",
	Auth:        authAny,
	Description: "List the sessions an ask's answer and replies reach, but no session that holds a Legion role of a project the caller does not see; while the listener does not answer the read of its sessions, a caller who does not see every project is listed none.",
	Handler:     (*server).listAskFollowers,
	Successor:   deletedFor(http.MethodGet, "/asks/{id}?include=thread"),
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: askFollowersRead{}},
})
