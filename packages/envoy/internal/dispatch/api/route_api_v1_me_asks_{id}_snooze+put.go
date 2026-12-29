package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/me/asks/{id}/snooze",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightUntilPrivate,
	Description: "Snooze an inbox row for the caller until snoozed_until.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).putAskSnooze(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=ask"),
	WriteClass:  routing.ScopeSession,
	ID:          &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.UserAskSnooze{}, Request: askSnoozeInput{},
	},
})
