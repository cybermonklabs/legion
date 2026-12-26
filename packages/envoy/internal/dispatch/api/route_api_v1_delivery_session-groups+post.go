package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:     http.MethodPost,
	Pattern:    "/api/v1/delivery/session-groups",
	Auth:       authAny,
	Sight:      sightFiltered,
	OwnerRules: []store.OwnerRule{delivery.OwnerManagesSessionGroups},
	Description: "Create a Delivery session group {name, sessions}: the group becomes the Parent agent of every pull request whose first session it holds. " +
		"The timeline lists only groups whose complete membership the caller can read (session_groups). " +
		"A session in another visible group returns 409 SESSION_IN_GROUP. A visible group name already in use, ignoring case, returns 409 SESSION_GROUP_NAME_TAKEN. " +
		"A name that matches the latest title of a visible session outside the group returns 409 SESSION_GROUP_NAME_IS_SESSION_TITLE. " +
		"An inaccessible session or a collision with an inaccessible group returns 404 without its details. " +
		"A blank name or no sessions returns 400 SESSION_GROUP_INPUT.",
	Handler:    (*server).createDeliverySessionGroup,
	Successor:  successorIs(http.MethodPost, "/session-groups"),
	WriteClass: scopeDeployment,
	Shape: routeShape{
		Status: http.StatusCreated, Response: delivery.SessionGroup{}, Request: createDeliverySessionGroupInput{},
	},
})
