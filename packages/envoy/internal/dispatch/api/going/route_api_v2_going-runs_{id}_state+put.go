package going

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Going: goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Description: "Set state to stopped on the caller's run and release its lease. Omit reason or use stopped for Stop. " +
			"Use superseded when the person's next message replaces the run. An ended run is returned unchanged. " +
			"A repeat under the same Idempotency-Key answers the run as the caller reads it now.",
		Handler: (&Server{Server: s}).stopMyGoingRun, Resource: "state", Kind: routing.KindState,
		AuthorizeStoredSuccess: (&Server{Server: s}).replayGoingStop,
		Body:                   routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"stopped": reflect.TypeFor[stopGoingRunStateInput]()}},
		Scope:                  routing.ScopeDeployment,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:                    &routing.IDRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals:               []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal, {Condition: apicode.GoingStopReasonInvalid, Code: apicode.InvalidBody}},
	}
})
