package going

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn, OnRequestPool: true,
		OwnerRules:  []ownerrule.Rule{store.OwnerReadsIssueInheritance},
		Description: "Set state to stopped on the caller's run and release its lease. An ended run is returned unchanged.",
		Handler:     (&Server{Server: s}).stopMyGoingRun, Resource: "state", Kind: routing.KindState,
		AuthorizeStoredSuccess: (&Server{Server: s}).rereadStoppedGoingRun,
		Body:                   routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"stopped": reflect.TypeFor[stopGoingRunStateInput]()}},
		Scope:                  routing.ScopeDeployment,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:                    &routing.IDRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals:               []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
