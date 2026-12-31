//go:build testhooks

package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/_test/safe-delete",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightDeploymentForAPI,
	Description: "Test hook: {capability_check_off, delete_count_fence_off, generation_check_off, store_delay_ms, observer_delay_ms, fail_next_append, hold_off_artifact, settlement_commit_pause, parked_append_pause, earlier_page_close_4410, count_check_open_flag_only} " +
		"sets every switch of the safe delete on this process at once, so a switch the body leaves out turns its check back on. " +
		"Answers 204; a negative store_delay_ms or observer_delay_ms, or a fail_next_append, hold_off_artifact, settlement_commit_pause or parked_append_pause that is no document's id, is 400 INVALID_BODY.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).setSafeDeleteSwitches(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: safeDeleteSwitchesInput{}},
})
