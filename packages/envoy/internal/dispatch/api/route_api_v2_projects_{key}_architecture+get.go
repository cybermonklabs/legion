package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsIssueInheritance},
		Method:     http.MethodGet, Pattern: "/projects/{key}/architecture", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  s.declaredRead("GET /api/v1/projects/{key}/architecture"),
		Description: "A project's component tree with the work attached: " +
			"its sources' sync bookkeeping, each component with its source repository, " +
			"per-component counts and issue rows, the issues outside the model - unassigned or declared not " +
			"architectural - and in retired_links the issues whose links name a retired component, even one a live " +
			"component it links to still counts. With Dispatch-Trees: 1 each component's prose carries " +
			"its display tree. A read-only token may call it. 404 SOURCE_NOT_FOUND for a project with no architecture " +
			"source, 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.getArchitectureTreeV2,
		Resource: "architecture", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: architectureTreeRead{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, projectHasNoSourceRefusal},
	}
})
