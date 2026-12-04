package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/me/issues/{key}/state",
	Auth:    authAny,
	Description: "Update the caller's read state for an issue. last_read_seq moves forward only. " +
		"A lower mark keeps the stored position and returns it. " +
		"A mark that moves no position leaves last_read_seq out of the changed list of its user_state.updated event. " +
		"last_read_seq ranges from 0 to 2147483647 (the largest event position the store holds). " +
		"Any other value is 400 INVALID_STATE.",
	Handler:     (*server).putUserState,
	Successor:   successorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=issue", "id={key}"),
	WriteClass:  scopeSession,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape: routeShape{
		Status: http.StatusOK, Response: userIssueState{}, Request: userIssueStateInput{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: userStateStaleError{}}},
	},
})
