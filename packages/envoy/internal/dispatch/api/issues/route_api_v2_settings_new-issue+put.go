package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/settings/new-issue", Caller: core.CallerRule{Kind: core.CallerSettingsForAPI}, Versions: core.OnlyV2ForAPI,
		Resource: "new-issue", Kind: core.KindSingletonForAPI,
		Sight:       core.SightOpenOnlyForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerWritesNewIssueSettings},
		Description: "Replace the label and session used by the search bar when it files an issue. Both fields are required; an empty field clears that setting, except that a session the caller may not see stays. This deployment-wide setting takes precedence over the environment. Missing or invalid fields are refused with 400 INVALID_BODY; a field of the wrong JSON type is refused with 400 INVALID_JSON. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     (&Server{Server: s}).PutNewIssueSettings,
		Going:       goingapi.Declared{Records: map[string]string{"session": "GET /agents"}, Row: "Set the new-issue settings", Words: map[string]string{"session": "agent session"}, Example: "send new issues to the triage session by default"},
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: putNewIssueSettingsInput{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.NewIssueSettings{}},
		Scope:       core.ScopeDeploymentForAPI,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.SettingValueInvalid, Code: apicode.InvalidBody}},
		RefusalForm: core.RefusalProblem,
	}
})
