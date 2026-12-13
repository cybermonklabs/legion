package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/privacy/confirmations/{stopper}", Auth: authAny,
		Description: "Confirm the exact closing_since generation. Only the project's proven broker daemon session holding legion-status confirms daemon; each other declared stopper requires its own verified projected service-account subject. No caller confirms broker. The accepted proof commits before Dispatch attempts completion; a waiting switch does not reject an accepted proof.",
		Handler:     s.putClosingConfirmation, Body: requestBody{Kind: bodyJSON, Type: closingConfirmationInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: closingConfirmation{}},
		Scope: scopeProject, ProjectOf: projectPathProject, Resource: "confirmation", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, databaseUnavailableRefusal,
			{Condition: apicode.ClosingProofInvalid, Code: apicode.ClosingConfirmationInput},
			{Condition: apicode.ClosingConfirmerMissing, Code: apicode.ClosingConfirmerRequired},
			{Condition: apicode.ClosingGenerationChanged, Code: apicode.ClosingStateChanged}},
	}
})
