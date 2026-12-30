package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/me/asks/{id}/snooze",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	Description: "Snooze an inbox row for the caller until snoozed_until.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).PutAskSnooze(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=ask"),
	WriteClass:  core.ScopeSessionForAPI,
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.UserAskSnooze{}, Request: askSnoozeInput{},
	},
})
