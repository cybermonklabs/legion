package legion

import (
	"net/http"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}", Caller: routing.Caller{Kind: routing.CallerWorkflowWaitSession}, Versions: routing.OnlyV2,
		Sight:       routing.SightPath,
		Description: legionops.DeclareWait.Huma.Description,
		Handler:     (&Server{Server: s}).putWorkflowWait, Resource: "waits", Kind: routing.KindItem, Key: "{id}",
		KeyedFor:            (&Server{Server: s}).workerTaskWaitKeyed,
		AuthorizeBeforeRun:  (&Server{Server: s}).authorizeWorkerWaitBeforeRun,
		AuthorizeRequestKey: (&Server{Server: s}).authorizeWorkerWaitKey,
		KeepsDecision:       (&Server{Server: s}).keepsWorkerTaskWait,
		Body:                routing.RequestBody{Kind: routing.BodyJSON, Type: workflowWaitRequest{}},
		Shape:               core.RouteShape{Status: http.StatusOK, Response: workflowstore.WorkflowWait{}},
		Scope:               routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		NoCommand: "program-only:workflow-wait",
		IDs:       &routing.IDRoute{Reason: "an exact issue wait UUID supplied by its architect, daemon or worker"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.AskMissingRefusal, core.IssueClosedRefusal, core.AskInvalidRefusal,
			core.ProjectNotCoveredRefusal,
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			{Condition: apicode.WorkflowWaitNotOnPerson, Code: apicode.AskNotOpen},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	}
})
