package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/settings/new-issue", Caller: routing.Caller{Kind: routing.CallerSettings}, Versions: routing.OnlyV2,
		Resource: "new-issue", Kind: routing.KindSingleton,
		Sight:       routing.SightOpenOnly,
		OwnerRules:  []ownerrule.Rule{store.OwnerWritesNewIssueSettings},
		Description: "Remove the stored new-issue defaults and restore the deployment's environment defaults. A bearer whose credential proves no session names its acting session in actor. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Going:       goingapi.Declared{Row: "Restore the default new-issue settings", Example: "put the new-issue settings back to their defaults"},
		Handler:     (&Server{Server: s}).deleteNewIssueSettings,
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		Scope:       routing.ScopeDeployment,
		RefusalForm: routing.RefusalProblem,
	}
})
