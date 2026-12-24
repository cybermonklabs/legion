package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/me/asks/{id}/snooze", SeenTarget: SeenAsk,
	Auth:        authAny,
	Sight:       sightUntilPrivate,
	Description: "Un-snooze an inbox row for the caller.",
	Handler:     (*server).deleteAskSnooze,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=ask"),
	WriteClass:  scopeSession,
	ID:          &idRoute{Kind: "ask", NoNotFound: true},
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape:       routeShape{Status: http.StatusNoContent},
})
