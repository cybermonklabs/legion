package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/me/asks/{id}/snooze",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	Description: "Snooze an inbox row for the caller until snoozed_until.",
	Handler:     askRoute((*askroutes.Routes).PutSnooze),
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=ask"),
	WriteClass:  core.ScopeSessionForAPI,
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: askroutes.UserAskSnooze{}, Request: askroutes.AskSnoozeInput{},
	},
})
