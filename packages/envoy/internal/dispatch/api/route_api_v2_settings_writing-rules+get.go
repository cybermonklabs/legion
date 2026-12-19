package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/writing-rules", Auth: authAny,
		AuthBeforeDecode: true,
		Read:             readNoHistory,
		Description:      "The CLI's written-rules refusal as this deployment configured it: refusal, on or off, and extra, the extra rule sets in display order. Defaults to off and an empty list. Any signed-in caller reads it.",
		Handler:          s.getWritingRulesSettings,
		// A report: a singleton must be named by its singular last segment, and this URL is fixed.
		Resource: "writing-rules", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: writingRulesSettings{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
