package api

import (
	"net/http"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/me/asks/{id}/snooze",
	Caller:      callerRule{Kind: callerPerson},
	Sight:       sightUntilPrivate,
	Description: "Un-snooze an inbox row for the caller.",
	Handler:     askRoute((*askroutes.Routes).DeleteSnooze),
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=ask"),
	WriteClass:  scopeSession,
	ID:          &idRoute{Kind: "ask", NoNotFound: true},
	Shape:       routeShape{Status: http.StatusNoContent},
})
