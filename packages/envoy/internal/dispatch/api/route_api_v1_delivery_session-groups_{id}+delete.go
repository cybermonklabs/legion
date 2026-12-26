package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:     http.MethodDelete,
	Pattern:    "/api/v1/delivery/session-groups/{id}",
	Auth:       authAny,
	Sight:      sightFiltered,
	OwnerRules: []store.OwnerRule{delivery.OwnerManagesSessionGroups},
	Description: "Delete a Delivery session group; its sessions show as themselves again." +
		" A non-UUID group ID returns 400 SESSION_GROUP_ID_INPUT. An unknown or inaccessible group returns 404 NOT_FOUND.",
	Handler:    (*server).deleteDeliverySessionGroup,
	Successor:  successorIs(http.MethodDelete, "/session-groups/{id}"),
	WriteClass: scopeDeployment,
	ID:         &idRoute{Reason: "a Delivery session group id"},
	Shape:      routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
