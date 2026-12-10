package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/work-capability", Auth: authAny, Versions: onlyV2,
		Read: readNoHistory,
		Description: "The canonical-work protocol_version and this server's enabled entry setting. Protocol version 1 is supported. " +
			"An absent, unreadable, malformed or incompatible answer grants no capability. Disabling entry retains existing bindings and reservations.",
		Handler: s.getWorkCapability, Resource: "work-capability", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: workgraph.WorkCapability{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
