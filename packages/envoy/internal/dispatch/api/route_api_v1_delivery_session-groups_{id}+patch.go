package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:     http.MethodPatch,
	Pattern:    "/api/v1/delivery/session-groups/{id}",
	Auth:       authAny,
	Sight:      sightFiltered,
	OwnerRules: []store.OwnerRule{delivery.OwnerManagesSessionGroups},
	Description: "Rename a Delivery session group, add sessions to it and remove sessions from it {name?, add?, remove?}, with the create route's refusals; 400 SESSION_GROUP_INPUT for an edit that would leave it empty." +
		" A non-UUID group ID returns 400 SESSION_GROUP_ID_INPUT. An unknown or inaccessible group returns 404 NOT_FOUND.",
	Handler:    (*server).updateDeliverySessionGroup,
	Successor:  successorIs(http.MethodPatch, "/session-groups/{id}"),
	WriteClass: scopeDeployment,
	ID:         &idRoute{Reason: "a Delivery session group id"},
	Shape: routeShape{
		Status: http.StatusOK, Response: delivery.SessionGroup{}, Request: updateDeliverySessionGroupInput{},
	},
})
