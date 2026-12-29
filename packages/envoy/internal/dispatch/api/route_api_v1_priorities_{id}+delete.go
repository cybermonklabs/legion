package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/priorities/{id}",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightUntilPrivate,
	Description: "Delete a priority: its state is written gone and no row is removed, so the listing answers without it while its history still names who ended it and when. An id no priority carries is 404 PRIORITY_NOT_FOUND; 204 otherwise.",
	Handler:     (*server).deletePriority,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodDelete, "/priorities/{id}"),
	WriteClass:  scopeDeployment,
	ID:          &idRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
