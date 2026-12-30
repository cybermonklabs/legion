package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/settings/new-issue", Caller: core.CallerRule{Kind: core.CallerSettingsForAPI},
		Resource: "new-issue", Kind: core.KindSingletonForAPI,
		Sight:       core.SightOpenOnlyForAPI,
		Description: "Replace the label and session used by the search bar when it files an issue. Both fields are required; an empty field clears that setting. This deployment-wide setting takes precedence over the environment. Missing or invalid fields are refused with 400 INVALID_BODY; a field of the wrong JSON type is refused with 400 INVALID_JSON. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     (&server{Server: s}).putNewIssueSettings,
		GoingExempt: core.GoingWriteNoToolYet,
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: putNewIssueSettingsInput{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.NewIssueSettings{}},
		Scope:       core.ScopeDeploymentForAPI,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.SettingValueInvalid, Code: apicode.InvalidBody}},
		RefusalForm: core.RefusalProblem,
	}
})
