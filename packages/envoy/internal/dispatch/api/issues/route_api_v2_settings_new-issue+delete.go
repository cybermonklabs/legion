package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/settings/new-issue", Caller: core.CallerRule{Kind: core.CallerSettingsForAPI}, Versions: core.OnlyV2ForAPI,
		Resource: "new-issue", Kind: core.KindSingletonForAPI,
		Sight:       core.SightOpenOnlyForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerWritesNewIssueSettings},
		Description: "Remove the stored new-issue defaults and restore the deployment's environment defaults. A bearer whose credential proves no session names its acting session in actor. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Going:       goingapi.Declared{Row: "Restore the default new-issue settings", Example: "put the new-issue settings back to their defaults"},
		Handler:     (&Server{Server: s}).deleteNewIssueSettings,
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		Scope:       core.ScopeDeploymentForAPI,
		RefusalForm: core.RefusalProblem,
	}
})
