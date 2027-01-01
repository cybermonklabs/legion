//go:build testhooks

package checkins

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/check-ins/_test/clock",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: "Test hook: set Dispatch's check-in clock to the server's clock plus offset_seconds, so a due time comes without a wait. " +
		"The offset lives in the Dispatch process that answers, so a stack of more than one API process moves the clock of only that one.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).setCheckInClock(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape:      core.RouteShape{Status: http.StatusOK, Request: checkInClockInput{}, Response: core.TestHookOK{}},
})
