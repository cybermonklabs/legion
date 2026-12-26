package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/session-groups/{id}", Auth: authAny, Versions: onlyV2,
		Sight:      sightFiltered,
		OwnerRules: []store.OwnerRule{delivery.OwnerManagesSessionGroups},
		Description: "Rename a Delivery session group, add sessions to it and remove sessions from it, " +
			"answering the group, with the create's refusals; 400 SESSION_GROUP_INPUT for a blank " +
			"name or an edit that would leave it empty. " + sessionGroupText + " 404 SESSION_GROUP_NOT_FOUND for an " +
			"unknown or inaccessible group.",
		Handler:  s.updateSessionGroupV2,
		Resource: "session-groups", Kind: kindItem, Key: "{id}",
		Body:     requestBody{Kind: bodyJSON, Type: updateDeliverySessionGroupInput{}},
		Shape:    routeShape{Status: http.StatusOK, Response: delivery.SessionGroup{}},
		Scope:    scopeDeployment,
		IDs:      v2SessionGroupIDs(),
		Refusals: sessionGroupWriteRefusals(undeclaredKeyRefusal, sessionGroupMissingRefusal),
	}
})
