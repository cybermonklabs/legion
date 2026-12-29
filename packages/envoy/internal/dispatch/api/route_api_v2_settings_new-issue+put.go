package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/settings/new-issue", Caller: callerRule{Kind: callerSettings},
		Resource: "new-issue", Kind: kindSingleton,
		Sight:       sightOpenOnly,
		OwnerRules:  []store.OwnerRule{store.OwnerWritesNewIssueSettings},
		Description: "Replace the label and session used by the search bar when it files an issue. Both fields are required; an empty field clears that setting, except that while any project is private a session the caller may not see stays. This deployment-wide setting takes precedence over the environment. Missing or invalid fields are refused with 400 INVALID_BODY; a field of the wrong JSON type is refused with 400 INVALID_JSON. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     s.putNewIssueSettings,
		GoingExempt: goingWriteNoToolYet,
		Body:        requestBody{Kind: bodyJSON, Type: putNewIssueSettingsInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: newIssueSettings{}},
		Scope:       scopeDeployment,
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, {Condition: apicode.SettingValueInvalid, Code: apicode.InvalidBody}},
	}
})
