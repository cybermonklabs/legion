//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/_test/safe-delete",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: "Test hook: {capability_check_off, delete_count_fence_off, generation_check_off, store_delay_ms, observer_delay_ms, fail_next_append, hold_off_artifact, settlement_commit_pause, parked_append_pause, earlier_page_close_4410} " +
		"sets every switch of the safe delete on this process at once, so a switch the body leaves out turns its check back on. " +
		"Answers 204; a negative store_delay_ms or observer_delay_ms, or a fail_next_append, hold_off_artifact, settlement_commit_pause or parked_append_pause that is no document's id, is 400 INVALID_BODY.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).setSafeDeleteSwitches(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: safeDeleteSwitchesInput{}},
})
