package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/session-groups/{id}", Auth: authAny, Versions: onlyV2,
		Sight:      sightFiltered,
		OwnerRules: []store.OwnerRule{delivery.OwnerManagesSessionGroups},
		Description: "Delete a Delivery session group: the group and its memberships go, and its sessions " +
			"show as themselves again. 204. " + sessionGroupText + " 404 SESSION_GROUP_NOT_FOUND for an unknown or " +
			"inaccessible group.",
		Handler:  s.deleteSessionGroupV2,
		Resource: "session-groups", Kind: kindItem, Key: "{id}",
		Body:     requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:    routeShape{Status: http.StatusNoContent},
		Scope:    scopeDeployment,
		IDs:      v2SessionGroupIDs(),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, sessionGroupMissingRefusal},
	}
})
