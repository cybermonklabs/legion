package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/going-requests/{id}/cancel", Auth: authAny, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Stop a read-only answer owned by the calling credential. Set reason to superseded when a new question replaces it. A completed answer keeps its ending.",
		Handler:     s.cancelGoingRequest,
		Resource:    "cancel", Kind: kindSingleton,
		Body:     requestBody{Kind: bodyJSON, Type: goingCancelInput{}},
		Shape:    routeShape{Status: http.StatusOK, Response: goingCancellation{}},
		Scope:    scopeSession,
		IDs:      &idRoute{Reason: "a going request's id, resolved only for its author"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRequestMissingRefusal},
	}
})
