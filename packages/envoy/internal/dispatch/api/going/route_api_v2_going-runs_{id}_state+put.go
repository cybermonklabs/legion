package going

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Going: goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight: core.SightOwnForAPI,
		Description: "Set state to stopped on the caller's run and release its lease. Omit reason or use stopped for Stop. " +
			"Use superseded when the person's next message replaces the run. An ended run is returned unchanged. " +
			"A repeat under the same Idempotency-Key answers the run as the caller reads it now.",
		Handler: (&Server{Server: s}).stopMyGoingRun, Resource: "state", Kind: core.KindStateForAPI,
		AuthorizeStoredSuccess: (&Server{Server: s}).replayGoingStop,
		Body:                   core.RequestBodyForAPI{Kind: core.BodyStateUnionForAPI, Arms: map[string]reflect.Type{"stopped": reflect.TypeFor[stopGoingRunStateInput]()}},
		Scope:                  core.ScopeDeploymentForAPI,
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:                    &core.IdRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals:               []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal, {Condition: apicode.GoingStopReasonInvalid, Code: apicode.InvalidBody}},
		RefusalForm:            core.RefusalProblem,
	}
})
