package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/text-model", Auth: authAny, Versions: onlyV2,
		Read:        declaredRead("GET /api/v1/going/capability"),
		Description: goingCapabilityDescription,
		Handler:     s.getGoingCapability,
		Resource:    "text-model", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: goingCapability{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
