package checks

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/results/{id}/state", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Retract one recorded result, with the reason it is wrong, a bearer " +
			"naming its session in actor. The retraction is a record of its own: the result is neither updated nor " +
			"deleted, and both stay readable. Three callers are admitted and every other is 403 RETRACTION_FORBIDDEN: " +
			"the session that recorded the result, a session holding the Dispatch claim of the issue it was recorded " +
			"on, and a caller whose credential carries a person. A closed issue and a check of any when are retracted " +
			"here. Answers the result with retracted, without a supersession of a result that the caller does not see, and appends result.retracted on the " +
			"check's issue; the same retraction by the caller who made it answers the result and writes nothing, and " +
			"any other retraction of a retracted result is 409 RESULT_RETRACTED. A blank reason is 400 " +
			"RETRACTION_INPUT, any other state 400 STATE_INVALID. 404 RESULT_NOT_FOUND for an id no result has and, " +
			"before every rule above, for a result whose recording issue's project or check issue's project " +
			"the caller does not read.",
		Going:    goingapi.Declared{Row: "Retract", Words: map[string]string{"id": "result"}, Lookup: map[string]string{"id": "result"}, Content: []string{"verdict", "observed", "retracted"}, Arms: []goingapi.Arm{{Value: "retracted", Example: "take back the result for the e2e check, it was a flake"}}},
		Handler:  (&Server{Server: s}).putResultStateV2,
		Resource: "state", Kind: core.KindStateForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyStateUnionForAPI, Arms: map[string]reflect.Type{"retracted": reflect.TypeFor[RetractResultStateInput]()}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: displaymodel.CheckResult{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathResultForAPI, HidesRow: core.MissingResultV2,
		IDs: &core.IdRoute{Reason: "a check result id"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, resultMissingRefusal,
			{Condition: apicode.ResultRetractedBefore, Code: apicode.ResultRetracted},
			{Condition: apicode.RetractionByOther, Code: apicode.RetractionForbidden},
			{Condition: apicode.RetractionReasonBlank, Code: apicode.RetractionInput},
			core.ProjectNotCoveredRefusal,
		},
	}
})
