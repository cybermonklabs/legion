package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/access/tokens/{id}", Caller: callerRule{Kind: callerPersonApprove},
		Description: "Revoke a live personal token that names this project. A visible project requires its owner, or the response is 403 PROJECT_OWNER_REQUIRED. A hidden or missing project is 404 PROJECT_NOT_FOUND. An id that names no live token listing this project is 404 PROJECT_TOKEN_NOT_FOUND (NOT_FOUND in /api/v1).",
		Handler:     s.revokeProjectAgentToken,
		Resource:    "tokens", Kind: kindItem, Key: "{id}",
		Scope: scopeProject, ProjectOf: projectPathProject,
		IDs:   &idRoute{Reason: "a personal agent token id"},
		Shape: routeShape{Status: http.StatusNoContent},
		Refusals: projectAccessWriteRefusals(projectTokenMissingRefusal,
			apicode.Refusal{Condition: apicode.TokenIDMalformed, Code: apicode.TokenIDInput}),
	}
})
