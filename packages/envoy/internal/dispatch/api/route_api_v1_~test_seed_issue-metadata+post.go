//go:build testhooks

package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/seed/issue-metadata",
	Auth:        authAny,
	Description: "Test hook: writes one piece of legacy, future-build or non-route issue metadata that no product route writes: projects.next_number, clearing issues.created_by to null, stamping comments.author.service, inserting an external link bypassing URL validation, inserting an unknown-kind refs edge, or appending a non-route event (issue.pull_request_closed or backdated session-origin message.created). Exactly one member must be set.",
	Handler:     (*server).seedIssueMetadata,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}, Request: testSeedIssueMetadataInput{}},
})
