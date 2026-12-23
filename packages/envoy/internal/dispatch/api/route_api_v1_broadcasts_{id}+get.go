package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/broadcasts/{id}",
	Auth:        authAny,
	Sight:       sightUntilPrivate,
	Description: "One broadcast with every recipient's delivery attempts and replies, recipients in the order the send named them; a broadcast from before that order was stored falls back to created_at, id.",
	Handler:     (*server).getBroadcast,
	Successor:   successorIs(http.MethodGet, "/broadcasts/{id}"),
	ID:          &idRoute{Reason: "a broadcast id: one send to many sessions"},
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: broadcastRead{}},
})
