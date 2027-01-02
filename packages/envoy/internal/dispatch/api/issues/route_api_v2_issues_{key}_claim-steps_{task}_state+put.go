package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/claim-steps/{task}/state", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OnRequestPool: true,
		Description: "Record start, done or drop on a step in the current ordinary claim plan. " +
			"The proven session holding the claim can write while the issue is open and outside Legion. " +
			"Give a step name or its number for a task with named steps. For a task without named steps, omit step. " +
			"Dispatch records the time. Done or drop without a start leaves started_at null. " +
			"Start after an end reopens the step with a new start. Start reports unfinished needs and records the step anyway. " +
			"A repeat of the current state records no change. Unknown fields and unknown tasks or steps are 400 PLAN_INPUT.",
		Handler:  (&Server{Server: s}).putClaimStep,
		Resource: "state", Kind: routing.KindSingleton, Key: "{task}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: claimStepInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.ClaimStepChange{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		NoRequestKey: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, stepWriterRefusal,
			core.OwnerBusyRefusal, core.IssueClosedRefusal, {Condition: apicode.PlanInputInvalid, Code: apicode.PlanInput},
		},
	}
})
