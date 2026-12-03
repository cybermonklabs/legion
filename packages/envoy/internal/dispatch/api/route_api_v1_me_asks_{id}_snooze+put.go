package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/me/asks/{id}/snooze",
	Caller:      callerRule{Kind: callerPerson},
	OwnerRules:  []store.OwnerRule{store.OwnerSessionProject},
	Description: "Snooze an inbox row for the caller until snoozed_until.",
	Handler:     (*server).putAskSnooze,
	Successor:   successorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=ask"),
	WriteClass:  scopeSession,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: userAskSnooze{}, Request: askSnoozeInput{},
	},
})
