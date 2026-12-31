//go:build testhooks

package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/settings/new-issue/_test",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightDeployment,
	Description: "Test hook: {label, session} replaces, on the process the call lands on, the new-issue label and session GET /api/v1/settings/new-issue answers from its environment; an empty value is none.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).setNewIssueSettings(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.NewIssueSettings{}, Request: newIssueSettingsInput{},
	},
})
