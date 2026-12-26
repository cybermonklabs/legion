package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-groups", Auth: authAny, Versions: onlyV2,
		Sight:      sightFiltered,
		OwnerRules: []store.OwnerRule{delivery.OwnerManagesSessionGroups},
		Description: "Create a Delivery session group, answering 201 the group. " +
			sessionGroupText + " A blank name, no " +
			"session, or a blank session id is 400 SESSION_GROUP_INPUT; a session another visible group holds is 409 " +
			"SESSION_IN_GROUP, a name another visible group has 409 SESSION_GROUP_NAME_TAKEN, and a name that is the title of " +
			"a visible session outside the group 409 SESSION_GROUP_NAME_IS_SESSION_TITLE. " +
			"An inaccessible session or a collision with an inaccessible group returns 404 without its details.",
		Handler:  s.createSessionGroupV2,
		Resource: "session-groups", Kind: kindCollection, Key: "{id}",
		Body:     requestBody{Kind: bodyJSON, Type: createDeliverySessionGroupInput{}},
		Shape:    routeShape{Status: http.StatusCreated, Response: delivery.SessionGroup{}},
		Scope:    scopeDeployment,
		Refusals: sessionGroupWriteRefusals(undeclaredKeyRefusal, sessionGroupMissingRefusal),
	}
})
