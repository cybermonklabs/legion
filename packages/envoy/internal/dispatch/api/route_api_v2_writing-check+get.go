package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/writing-check", Auth: authAny,
		Read: readNoHistory, // Answers the check as this process runs it, from constants.
		Description: "The writing check as this process runs it: rules, the structure rules it applies to each agent " +
			"write; rules_left_out, every rule it does not apply, each {id, reason}; detector, why the phrase detector " +
			"does not run in it; bundle_model_id, the model id its rule bundle was measured with, empty while it pins " +
			"none; and refuses, always false: the check records what it finds in writing_check_events and refuses no " +
			"write. Any signed-in caller reads it.",
		Handler:  s.getWritingCheck,
		Resource: "writing-check", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: writingCheckState{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
