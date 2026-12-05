package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/session-groups/{id}", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerClaimedSessionHidden, store.OwnerGroupMembershipRead},
		Description: "Delete a Delivery session group: the group and its memberships go, and its sessions " +
			"show as themselves again. 204. " + sessionGroupText + " 404 SESSION_GROUP_NOT_FOUND for an id no group " +
			"carries; 409 SESSION_GROUP_HOLDS_UNSEEN for a group that holds a session the caller may not see, whose membership the write would change, and nothing is written.",
		Handler:  s.deleteSessionGroupV2,
		Resource: "session-groups", Kind: kindItem, Key: "{id}",
		Body:     requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:    routeShape{Status: http.StatusNoContent},
		Scope:    scopeDeployment,
		IDs:      v2SessionGroupIDs(),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, sessionGroupMissingRefusal, sessionGroupHoldsUnseenRefusal},
	}
})
