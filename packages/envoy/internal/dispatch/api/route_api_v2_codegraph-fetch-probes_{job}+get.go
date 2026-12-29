package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/codegraph-fetch-probes/{job}", Versions: onlyV2,
		Caller: callerRule{Kind: callerAdmin}, Sight: sightPath, Read: readNoHistory, ProjectOf: projectPathCodegraphOwner,
		Description: "Read a test fetch probe by the Job name from its queue receipt.",
		Handler:     s.getCodegraphProbe, Resource: "codegraph-fetch-probes", Kind: kindItem, Key: "{job}",
		Shape: routeShape{Status: http.StatusOK, Response: codegraphsched.ProbeStatus{}},
		Refusals: listRefusals(adminRequiredRefusal, projectMissingRefusal,
			apicode.Refusal{Condition: apicode.CodegraphRowMissing, Code: apicode.NotFound}),
	}
})
