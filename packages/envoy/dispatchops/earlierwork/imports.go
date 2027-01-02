package earlierwork

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var (
	reportInput    = apicode.Refusal{Condition: apicode.RunReportInputInvalid, Code: apicode.RunReportInput}
	reportCaller   = apicode.Refusal{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden}
	noSession      = apicode.Refusal{Condition: apicode.RunReportCallerProvesNoSession, Code: apicode.ActorKind}
	reportConflict = apicode.Refusal{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict}
	graphMoved     = apicode.Refusal{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict}
	planInput      = apicode.Refusal{Condition: apicode.PlanInputInvalid, Code: apicode.PlanInput}
)

func documentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more,
		apicode.Refusal{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
		apicode.Refusal{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
		apicode.Refusal{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
		apicode.Refusal{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
		apicode.Refusal{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown},
	)
}

func importWrite(resource string, more ...apicode.Refusal) routing.Policy {
	return routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Scope: routing.ScopeProject,
		Sight: routing.SightPath, FullMembersOnly: true,
		Resource: resource, Kind: routing.KindItem, NoCommand: "program-only:" + resource,
		Refusals: documentRefusals(append(more, issueMissing, reportInput, reportCaller, noSession, reportConflict,
			apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			apicode.Refusal{Condition: apicode.SelectedPlanVersionMissing, Code: apicode.NotFound},
			apicode.Refusal{Condition: apicode.SelectedPlanMalformed, Code: apicode.InvalidMarkdown})...),
	}
}

var ImportWork = routing.Declare(Operations, routing.Operation[WorkImport, WorkImportAnswer]{
	Huma: operation(http.MethodPut, "/issues/{key}/workflow/import",
		"Convert the issue's earlier daemon work under one import identity. The issue's daemon supplies its exact plan, attempts, launches, reports and pending work. An identical retry returns the saved import. A different import cannot replace converted work."),
	Policy: importWrite("workflow-import", graphMoved, planInput),
})

var ContinueImport = routing.Declare(Operations, routing.Operation[ImportContinuation, ImportContinuationAnswer]{
	Huma: operation(http.MethodPut, "/issues/{key}/workflow/import/continuation",
		"Continue one worker the earlier daemon started during rollback. The selected import, team, inputs, positional run and session must still match. An exact retry returns the stored run identity."),
	Policy: importWrite("workflow-import-continuation"),
})

var CheckPreparedPull = routing.Declare(Operations, routing.Operation[PreparedPullCheck, PreparedPullCheckAnswer]{
	Huma: operation(http.MethodPost, "/issues/{key}/workflow/prepared-pull-check",
		"Check whether the unique current same-repository open pull on the legacy task's branch contains every supplied saved input. "+
			"Only the issue's own proved daemon may call this read. The daemon supplies the complete saved input map and checks the saved attempt before using the answer. "+
			"If supplied, number and head must match the observed pull. Only reason prepared includes the pull and permits a prepared start."),
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Scope: routing.ScopeNoWrite, NoRequestKey: true,
		Sight: routing.SightPath, FullMembersOnly: true,
		Resource: "prepared-pull-check", Kind: routing.KindComputation, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{issueMissing, reportInput, reportCaller, noSession},
	},
})

type WorkImport struct {
	routing.Chain
	Issue string `path:"key"`
	Body  workflowstore.TaskWorkflowImport
}

type WorkImportAnswer struct {
	Body workflowstore.TaskWorkflowImportReceipt
}

type ImportContinuation struct {
	routing.Chain
	Issue string `path:"key"`
	Body  workflowstore.TaskImportContinuation
}

type ImportContinuationAnswer struct {
	Body workflowstore.TaskContinuationReceipt
}

type PreparedPullCheck struct {
	routing.Chain
	Issue string `path:"key"`
	Body  PreparedPullCheckInput
}

type PreparedPullCheckAnswer struct{ Body PreparedPullCheckResult }

type PreparedPullCheckInput struct {
	Repository string            `json:"repository" required:"true"`
	Branch     string            `json:"branch" required:"true"`
	Number     *int              `json:"number,omitempty" nullable:"false" minimum:"1"`
	Head       *string           `json:"head,omitempty" nullable:"false"`
	Task       string            `json:"task" required:"true"`
	Generation int64             `json:"generation" required:"true" minimum:"1"`
	Attempt    *int              `json:"attempt" required:"true" nullable:"false" minimum:"0"`
	Inputs     map[string]string `json:"inputs" required:"true" nullable:"false"`
}

type PreparedPullCheckResult struct {
	Reason                     string        `json:"reason"`
	Pull                       *PreparedPull `json:"pull,omitempty"`
	PreparedPlacementSupported bool          `json:"prepared_placement_supported,omitempty"`
}

type PreparedPull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	BaseRef    string `json:"base_ref"`
}
