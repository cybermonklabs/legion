package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
		Method:     http.MethodPut, Pattern: "/going-requests/{id}/cancellation", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Stop an answer owned by the calling credential. Omit reason or use stopped for Stop. Use superseded when another question replaces it. A repeat returns the original cancellation time and keeps the first ending.",
		Handler:     s.cancelGoingRequest,
		Resource:    "cancellation", Kind: kindSingleton,
		Body:     requestBody{Kind: bodyJSON, Type: goingCancelInput{}, Optional: true},
		Shape:    routeShape{Status: http.StatusOK, Response: goingCancellation{}},
		Scope:    scopeSession,
		IDs:      &idRoute{Reason: "a going request's id, resolved only for its author"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRequestMissingRefusal},
	}
})
