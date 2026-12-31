package going

import (
	"net/http"
	"reflect"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightOwnForAPI,
		Description: "Set state to stopped on the caller's run and release its lease. An ended run is returned unchanged.",
		Handler:     (&Server{Server: s}).stopMyGoingRun, Resource: "state", Kind: core.KindStateForAPI,
		AuthorizeStoredSuccess: (&Server{Server: s}).rereadStoppedGoingRun,
		Body:                   core.RequestBodyForAPI{Kind: core.BodyStateUnionForAPI, Arms: map[string]reflect.Type{"stopped": reflect.TypeFor[stopGoingRunStateInput]()}},
		Scope:                  core.ScopeDeploymentForAPI,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:                    &core.IdRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals:               []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal},
		RefusalForm:            core.RefusalProblem,
	}
})
