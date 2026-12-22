package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/settings/new-issue/_test",
	Auth:        authAny,
	Description: "Test hook: {label} replaces the search bar's new-issue label on this process. An empty value adds no label.",
	Handler:     (*server).setNewIssueSettings,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape: routeShape{
		Status: http.StatusOK, Response: newIssueLabelSettings{}, Request: newIssueSettingsInput{},
	},
})
