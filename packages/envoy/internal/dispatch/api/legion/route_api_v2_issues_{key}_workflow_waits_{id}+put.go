package legion

import (
	"net/http"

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
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionTool, core.LegionWorker, core.Launcher, core.LegionDaemon}, Pattern: "/issues/{key}/waits/{id}"},
		Sight:    routing.SightPath,
		Description: "Declare a wait on the named revision of an ask of this issue. The issue's current architect, " +
			"using its proven session, names the exact ask and revision. The first matching action or the optional deadline ends the wait. " +
			"A person can answer before registration. A retry must match the original declaration, including its deadline. " +
			"A daemon or the worker whose key is bound to the launch can declare a wait for an exact current task launch. " +
			"A worker supplies the wait UUID in Idempotency-Key and repeats the same body to recover the original reply. " +
			"Such a wait can say with own_job whether the agent waits for a background job of its own.",
		Handler: (&Server{Server: s}).putWorkflowWait, Resource: "waits", Kind: routing.KindItem, Key: "{id}",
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
<<<<<<< e93adcfc40880a160cb82980478787f29b3208a4
			core.OwnerBusyRefusal, core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.AskMissingRefusal, core.IssueClosedRefusal, core.AskInvalidRefusal,
=======
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.AskMissingRefusal, core.IssueClosedRefusal, core.AskInvalidRefusal,
			core.ProjectNotCoveredRefusal,
>>>>>>> 06aea8bb3c06785d100effcf2be14843bb78f53b
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			{Condition: apicode.WorkflowWaitNotOnPerson, Code: apicode.AskNotOpen},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	}
})
