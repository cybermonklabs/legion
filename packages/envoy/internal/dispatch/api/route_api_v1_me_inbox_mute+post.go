package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/me/inbox/mute",
	Auth:    authAny,
	Description: "Mute threads in the caller's Inbox: take them out as POST /api/v1/me/inbox/dismiss does with " +
		"{threads} and {seen_replies}, read and refused as that route reads them, and write each dismissal as " +
		"a mute. threads is required (400 INVALID_QUERY without it), and the route takes no narrowing. " +
		"restore true is 400 INVALID_QUERY, named: a mute never ends a mute, and Move to Inbox is POST " +
		"/api/v1/me/inbox/dismiss with restore. A row threads names that seen_replies leaves out is 400 " +
		"INVALID_QUERY in a mute's words. Each mute is held to seen_replies as a dismissal is, so a " +
		"mute buries no write nobody has read. A later write by somebody else leaves a muted thread " +
		"dismissed and marks that write read, so " +
		"the thread comes back to neither the Inbox nor any unread count, and the caller's own reply leaves " +
		"it muted. A row that is already dismissed is muted and keeps its dismissal's time; one already muted " +
		"is not changed. Only {restore: true} on POST /api/v1/me/inbox/dismiss or POST " +
		"/api/v1/me/inbox/dismiss-by-type ends a mute, with its dismissal. Answers {dismissed}, the number of " +
		"threads it changed, and appends the events POST /api/v1/me/inbox/dismiss does. GET " +
		"/api/v1/me/replies answers muted on every row.",
	Handler: (*server).muteInbox,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass:  scopeSession,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape: routeShape{
		Status: http.StatusOK, Response: inboxDismissResponse{}, Request: inboxMuteRequest{},
	},
})
