package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/codegraph-test-hold-status", Versions: onlyV2,
		Caller: callerRule{Kind: callerAdmin}, Sight: sightPath, Read: readNoHistory, ProjectOf: projectPathCodegraphOwner,
		Description: "Read a CodeGraph test hold's expiry and the object writers still draining.",
		Handler:     s.inspectCodegraphHold, Resource: "codegraph-test-hold-status", Kind: kindSingleton,
		Query: codegraphHoldQuery{}, Shape: routeShape{Status: http.StatusOK, Response: codegraphsched.HoldStatus{}},
		Refusals: listRefusals(adminRequiredRefusal, projectMissingRefusal, codegraphTestBucketsRefusal,
			apicode.Refusal{Condition: apicode.CodegraphRowMissing, Code: apicode.NotFound}),
	}
})
