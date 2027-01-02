package issueacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var EndWait = routing.Declare(Operations, routing.Operation[EndWaitInput, EndWaitAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/issues/{key}/waits/{id}/end",
		Description: "End a wait. The issue's current proven architect names the first matching answer in answer_event_id, or the declaration whose deadline is over in deadline_event_id, with a disposition. " +
			"The daemon of a task's launch ends the wait of that launch in task_wait, and says with end_reason how it ended. " +
			"The first end stands: a repeat answers it and writes nothing.",
	},
	Policy: routing.Policy{
		Programs:        []routing.Program{routing.LegionDaemon, routing.LegionTool},
		Sight:           routing.SightPath,
		Scope:           routing.ScopeProject,
		Caller:          routing.Caller{Kind: routing.CallerWorkflowWaitSession},
		FullMembersOnly: true,
		Resource:        "waits",
		Kind:            routing.KindItem,
		NoCommand:       "program-only:workflow-wait",
		IDs:             &routing.IDRoute{Reason: "the full UUID of the exact wait that ends"},
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, inputInvalid, reportForbidden, reportMissing, reportConflict,
			{Condition: apicode.WorkflowWaitAbsent, Code: apicode.WorkflowWaitMissing},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	},
})

type EndWaitInput struct {
	routing.Chain
	Key  string `path:"key"`
	ID   string `path:"id"`
	Body report.WaitEnd
}

type EndWaitAnswer struct{ Body workflowstore.WorkflowWait }
