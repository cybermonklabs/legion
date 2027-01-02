package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/architecture", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OnRequestPool: true, OwnerRules: []ownerrule.Rule{store.OwnerReadsIssueInheritance},
		Read: s.DeclaredRead("GET /api/v1/projects/{key}/architecture"),
		Description: "A project's component tree with the work attached: " +
			"its sources' sync bookkeeping, each component with its source repository, " +
			"per-component counts and issue rows, the issues outside the model - unassigned or declared not " +
			"architectural - and in retired_links the issues whose links name a retired component, even one a live " +
			"component it links to still counts. With Dispatch-Trees: 1 each component's prose carries " +
			"its display tree. A read-only token may call it. 404 SOURCE_NOT_FOUND for a project with no architecture " +
			"source, 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).getArchitectureTreeV2,
		Resource: "architecture", Kind: routing.KindReport,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: ArchitectureTreeRead{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, projectHasNoSourceRefusal},
	}
})
