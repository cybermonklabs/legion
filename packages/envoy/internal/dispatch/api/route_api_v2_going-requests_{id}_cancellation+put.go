package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/going-requests/{id}/cancellation", Auth: authAny, Versions: onlyV2,
		Description: "Stop a read-only answer owned by the calling credential. Omit reason or use stopped to stop the answer, or use superseded when a new question replaces it. A completed answer keeps its ending.",
		Handler:     s.cancelGoingRequest,
		Resource:    "cancellation", Kind: kindSingleton,
		Body:  requestBody{Kind: bodyJSON, Type: goingCancelInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: goingCancellation{}},
		Scope: scopeSession,
		IDs:   &idRoute{Reason: "a going request's id, resolved only for its author"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRequestMissingRefusal,
			{Condition: apicode.GoingCancelReasonInvalid, Code: apicode.InvalidBody}},
	}
})
