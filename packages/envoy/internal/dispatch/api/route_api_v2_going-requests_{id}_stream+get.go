package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-requests/{id}/stream", Auth: authAny, Versions: onlyV2,
		Read:        declaredRead("GET /api/v1/going/requests/{id}/stream"),
		Description: goingStreamDescription(),
		Handler:     s.streamGoingAnswer,
		Resource:    "stream", Kind: kindStream,
		Shape: routeShape{
			Status:             http.StatusOK,
			Opaque:             "the run's answer is a text/event-stream of hand-written id:/event:/data: frames, not one JSON body",
			OpaqueContentTypes: []string{"text/event-stream"},
		},
		IDs:      &idRoute{Reason: "a going request's run id, which the route reads for its own author alone and answers for itself"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRequestMissingRefusal},
	}
})
