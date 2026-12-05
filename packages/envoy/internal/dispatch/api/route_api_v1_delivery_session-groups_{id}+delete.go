package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/delivery/session-groups/{id}",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerClaimedSessionHidden, store.OwnerGroupMembershipRead},
	Description: "Delete a Delivery session group; its sessions show as themselves again. 409 SESSION_GROUP_HOLDS_UNSEEN for a group that holds a session the caller may not see, whose membership the write would change, and nothing is written.",
	Handler:     (*server).deleteDeliverySessionGroup,
	Successor:   successorIs(http.MethodDelete, "/session-groups/{id}"),
	WriteClass:  scopeDeployment,
	ID:          &idRoute{Reason: "a Delivery session group id"},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
