package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/limit-set", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/limits"),
		Description: "The bounds a write is held to, read from the constants that enforce them. " +
			"block_units is one body block's maximum length in UTF-16 code units. item_blocks is the maximum " +
			"number of blocks in one item body. ask_options is the maximum number of options in an ask. " +
			"ask_units bounds the combined question, option labels and option descriptions in UTF-16 code units. " +
			"event_body_units bounds the body an event includes in full, also in UTF-16 code units. " +
			"request_bytes bounds a JSON request body in UTF-8 bytes only where the route declares no specific limit. " +
			"document_bytes bounds a Markdown document in UTF-8 bytes. handoff_bytes bounds the decoded handoff body " +
			"in UTF-8 bytes. The dispatch limits command prints these values so clients need not copy the server's limits.",
		Handler:  s.getLimits,
		Resource: "limit-set", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: model.DispatchLimits{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
