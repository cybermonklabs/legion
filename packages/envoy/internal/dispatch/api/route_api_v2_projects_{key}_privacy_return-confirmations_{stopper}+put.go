package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/privacy/return-confirmations/{stopper}", Auth: authAny,
		Description: "Confirm the exact public_since generation of a return from closing or private. Only the project's proven broker daemon holding legion-status confirms daemon, and only the declared projected-token subject confirms store-fence. Other stoppers and credentials are refused. The two proofs may arrive in either order. A public project with no return generation, another return, or a new closing is 409 RETURN_STATE_CHANGED.",
		Handler:     s.putReturnConfirmation, Body: requestBody{Kind: bodyJSON, Type: returnConfirmationInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: returnConfirmation{}},
		Scope: scopeProject, ProjectOf: projectPathProject, Resource: "return-confirmation", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, databaseUnavailableRefusal,
			{Condition: apicode.ClosingProofInvalid, Code: apicode.ClosingConfirmationInput},
			{Condition: apicode.ClosingConfirmerMissing, Code: apicode.ClosingConfirmerRequired},
			{Condition: apicode.ReturnGenerationChanged, Code: apicode.ReturnStateChanged}},
	}
})
