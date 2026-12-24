package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/delivery/session-groups",
	Auth:    authAny,
	Sight:   sightUntilPrivate,
	Description: "Create a Delivery session group {name, sessions}: the group becomes the Parent agent of every pull request whose first session it holds; 409 SESSION_IN_GROUP for a session another group holds, 409 SESSION_GROUP_NAME_TAKEN for a name another group has, 409 SESSION_GROUP_NAME_IS_SESSION_TITLE for a name that is the title of a session outside the group. The timeline lists every group (session_groups)." +
		" The caller creates a Delivery session group with {name, sessions}. If the group includes the first " +
		"session of a pull request, Delivery displays its Parent agent as group:<id>. A session in another " +
		"group returns 409 SESSION_IN_GROUP. A group name already in use, ignoring case, returns 409 " +
		"SESSION_GROUP_NAME_TAKEN. A name that matches the latest title of a session outside the group " +
		"returns 409 SESSION_GROUP_NAME_IS_SESSION_TITLE. A blank name or no sessions returns 400 " +
		"SESSION_GROUP_INPUT.",
	Handler:     (*server).createDeliverySessionGroup,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodPost, "/session-groups"),
	WriteClass:  scopeDeployment,
	Shape: routeShape{
		Status: http.StatusCreated, Response: delivery.SessionGroup{}, Request: createDeliverySessionGroupInput{},
	},
})
