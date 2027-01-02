package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:        http.MethodGet,
	Pattern:       "/api/v1/projects/{key}/architecture", Ended: routing.EndedV1,
	Caller:        routing.Caller{Kind: routing.CallerSignedIn},
	Sight:         routing.SightPath,
	OnRequestPool: true,
	OwnerRules:    []ownerrule.Rule{store.OwnerReadsIssueInheritance},
	Description:   "A project's component tree with the work attached: its sources' sync bookkeeping, each component with its source repository, per-component counts and issue rows, plus unassigned, not-architectural, and retired-link issues; 404 SOURCE_NOT_FOUND without a source.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getArchitectureTree(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/projects/{key}/architecture"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: ArchitectureTreeRead{}},
})
