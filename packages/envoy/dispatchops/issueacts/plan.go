package issueacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var SelectPlan = routing.Declare(Operations, routing.Operation[SelectPlanInput, SelectPlanAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/issues/{key}/plan",
		Description: "Give the plan that the issue's work follows. The issue's proven daemon sends it until a team takes the issue's plan task, and so can, by its own proven session, the issue's current architect while the issue runs, or the nearest architect above an issue that has none. " +
			"Once a team holds the plan task, the daemon of that team sends the plan, with plan_attempt and architect_session, or its architect does. " +
			"The body names the plan's id. An older plan does not replace a newer one: the answer is the plan that stands. " +
			"A plan that drops a task with work names the task in cancellations or in transfers. " +
			"With tasks_from_document and a null tasks, Dispatch reads the tasks from the plan_task blocks of the document version. " +
			"With previous_version and no tasks, the write selects a later version of the text of an imported plan. " +
			"A repeat answers the plan and writes nothing.",
	},
	Policy: routing.Policy{
		Programs:        []routing.Program{routing.LegionDaemon},
		Sight:           routing.SightPath,
		Scope:           routing.ScopeProject,
		Caller:          routing.Caller{Kind: routing.CallerIssuePlan, Record: "a plan"},
		FullMembersOnly: true,
		OwnerRules:      []ownerrule.Rule{store.OwnerAttributesPullRequests, store.OwnerJudgesChecks, store.OwnerStoresPullRequestHeads},
		Resource:        "plans",
		Kind:            routing.KindSingleton,
		NoRequestKey:    true,
		NoCommand:       "program-only:task-workflow",
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, inputInvalid, reportForbidden, reportConflict, projectNotCovered,
			{Condition: apicode.BearerNamesNoSession, Code: apicode.ActorKind},
			{Condition: apicode.StepWriterNotTheDaemon, Code: apicode.StepWriter},
			{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict},
			{Condition: apicode.PlanInputInvalid, Code: apicode.PlanInput},
			{Condition: apicode.PlanOfAnotherIssue, Code: apicode.PlanOtherIssue},
		},
	},
})

type SelectPlanInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body report.PlanSelection
}

type SelectPlanAnswer struct{ Body model.PlanRecord }
