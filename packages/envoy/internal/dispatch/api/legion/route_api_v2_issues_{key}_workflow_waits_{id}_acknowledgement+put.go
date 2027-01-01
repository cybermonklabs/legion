package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}/acknowledgement", Caller: routing.Caller{Kind: routing.CallerWorkflowWaitSession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "The current proven architect acknowledges the first matching answer or deadline. " +
			"For an answer, send answer_event_id. For a deadline, send the declaration event ID in deadline_event_id. " +
			"Repeating the same disposition returns the existing receipt. A daemon can settle the wait for its exact task launch, and say with end_reason how it ended. " +
			"The first end of a task wait stands with its reason.",
		Handler: (&Server{Server: s}).putWorkflowWaitAcknowledgement, Resource: "acknowledgement", Kind: routing.KindSingleton, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: workflowWaitAcknowledgement{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: workflowstore.WorkflowWait{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		NoCommand: "program-only:workflow-wait",
		IDs:       &routing.IDRoute{Reason: "the full UUID of the exact wait this acknowledgement settles"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.AskInvalidRefusal,
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			{Condition: apicode.WorkflowWaitAbsent, Code: apicode.WorkflowWaitMissing},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	}
})
