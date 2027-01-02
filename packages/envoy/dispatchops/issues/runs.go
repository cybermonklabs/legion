package issues

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	_ "github.com/sjawhar/envoy/internal/dispatch/api/core"
	_ "github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Runs is the read of every run of the steps of an issue.
var Runs = routing.Declare(Operations, routing.Operation[RunsInput, RunsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/issues/{key}/runs",
		Description: "Every run of the steps of the issue's workflow, with the tasks of its plan and, for a full member, its attestations and " +
			"the sessions that hold its roles, all read from one snapshot. The answer is whole: it has no pages and no limit, and a part that cannot be " +
			"read fails the request, so a run that is not in runs is a run that Dispatch does not hold or that the caller may not see. " +
			"runs holds the runs of every task and every generation, those of a task that no plan names too, in the order in which they were " +
			"made, then by id: neither changes, so a run that starts or ends moves no other run. A run's task, generation, kind and step " +
			"say where it belongs. " + incompleteRunText + "Of each run, " + runAttemptText + StepMembersText +
			". plan_document is the plan's {artifact_id, version} in force when the run started, or null if no plan was in force or it has no " +
			"document; without a start it is the newest plan of that generation. " + HiddenRunText + ContinuedRunText + runSummaryText +
			"tasks holds the tasks of the issue's newest plan, in the plan's order, whether a step of them ran or not, and [] with no plan: " +
			"document, the plan's {artifact_id, version} or null for a plan with no document; needs, the ids of the tasks that the task " +
			"needs, less each need of an issue the caller cannot see, [] for a task with no other, and null where the plan recorded none; and " +
			"planned, each step the plan gives the task, its place from 1, its role or role:key, and its state among the runs of the plan's " +
			"own generation: not started, running, or the result of its newest run. " +
			"attestations holds the attestations as GET /api/v2/issues/{key}/attestations answers them. " +
			"holders is each session that holds a role of the issue, as the Legion daemon last published them: " + SeenIssueRoleHoldersText +
			", two sessions of one role among them, each {role, session, claim, works_step, recorded_at}, by role then session. A reader that " +
			"wants one session of a role takes the one with works_step, then the newest recorded_at, then the greatest session. " +
			"holders_revision is the revision that PUT /api/v2/issues/{key}/role-holder-set takes as expected_revision. " +
			"To a limited member the answer has no attestations, no holders and no holders_revision, as the routes of these parts refuse " +
			"them. " +
			"include=conversation_sessions adds the sessions of the runs and the handoffs whose agent conversation the reader can open, " +
			"sorted: [] for a credential that does not act for a person. A closed issue's read too, and an issue with no plan and no run " +
			"answers [] for each. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2, Sight: routing.SightPath,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: runsAtACutText},
		Resource: "runs", Kind: routing.KindReport,
		AbsentFields: runsAbsentFields(),
		Refusals:     []apicode.Refusal{apicode.IssueMissingRefusal, apicode.FormNotServedAtACutRefusal},
	},
})

type RunsInput struct {
	routing.Chain
	Key string `path:"key"`
	routing.PastTime
	Include []string `query:"include" enum:"conversation_sessions"`
}

type RunsAnswer struct{ Body IssueRuns }

// IssueRunTask is one task of the newest plan of an issue, as model.StepTask gives it, without its runs.
type IssueRunTask struct {
	Task     string                  `json:"task"`
	Document *model.StepPlanDocument `json:"document"`
	Needs    *[]string               `json:"needs"`
	Planned  []model.PlannedStep     `json:"planned" nullable:"false"`
}

// IssueRun is one run of a step with the text of its report. Summary is null where the run has no report
// and where Dispatch holds only its step record, which keeps no text.
type IssueRun struct {
	model.StepRecord
	Summary *string `json:"summary"`
}

// IssueRuns is every run of the steps of an issue with the tasks of its newest plan and, for a full member, its
// attestations and the sessions that hold its roles.
type IssueRuns struct {
	Issue                string                           `json:"issue"`
	Tasks                []IssueRunTask                   `json:"tasks" nullable:"false"`
	Runs                 []IssueRun                       `json:"runs" nullable:"false"`
	Attestations         []model.AttestationRecord        `json:"attestations,omitzero" nullable:"false"`
	Holders              []model.IssueRoleHolderSetRecord `json:"holders,omitzero" nullable:"false"`
	HoldersRevision      *int64                           `json:"holders_revision,omitempty"`
	ConversationSessions *[]string                        `json:"conversation_sessions,omitempty"`
	Next                 *string                          `json:"next" description:"Always null: an answer holds every run of the issue, and no run is left out."`
}

const (
	roleHolderAtTheCut = "issue_role_session_holders and issue_role_holder_revisions keep only the present holders, " +
		"so no record gives the sessions that held the issue's roles at the cut."
	nativeRunAtTheCut = "No record gives the time at which a launch of a native run was confirmed, retired or given its execution model, " +
		"or at which its task was decided, and a report that an import stored can have no time of its own."
	requiredByStepRecord = "The web app and packages/envoy-client read a run from a type that requires this member, as the record of a step does, " +
		"and ask for no past time."
)

// undatedRunMembers is every member of a taken run whose value at a past time a run can have no record of.
var undatedRunMembers = []string{
	"agent", "end_commit", "ended_at", "model", "pull_request", "rating", "rating_reason", "repo", "report", "result", "session",
	"start_commit", "summary", "type",
}

func runsAbsentFields() []absent.Field {
	fields := []absent.Field{
		{Pointer: "/holders", Reason: roleHolderAtTheCut},
		{Pointer: "/holders_revision", Reason: roleHolderAtTheCut},
	}
	for _, member := range undatedRunMembers {
		field := absent.Field{Pointer: "/runs/*/" + member, Reason: nativeRunAtTheCut}
		if member != "summary" {
			field.StillRequired = requiredByStepRecord
		}
		fields = append(fields, field)
	}
	return fields
}

const incompleteRunText = "A run is in runs from the moment it is made, and what Dispatch does not know of it is empty or null: a taken run without " +
	"a launch has no session, agent, model or start_commit, and its result is stopped once its task has let it go or has left the plan, with ended_at null. " +
	"A run taken before its issue had a plan, or whose plan Dispatch no longer gives, has plan_document null, and generation 0 unless it is a merge, " +
	"a retro or a production check, whose task keeps its generation. A run with several launches gives the members of the one it reported from, else of the newest that " +
	"has a session, else of the newest: session, agent, type, model, start_commit, repo, pull_request, ended_at and the result stopped. " +
	"A stored run that names no task or no role fails the request, and the server's log names the run. " +
	"A taken run is one that POST /api/v2/issues/{key}/tasks/{task}/take made, one that Dispatch made when a task had to run again after a " +
	"failed report or check or after its issue's repository was corrected, or either of these brought by an import. Its step is 1, or 0 for " +
	"the kinds merge and retro. "

const runSummaryText = "summary is the text of the run's report: null for a run without a report, " +
	"and for a run of the older form until an import carries it on as a taken run and that run's report ends it. "

const runAttemptText = "attempt its place from 1, for a taken run among the taken runs of its generation, task and kind, and for every other run " +
	"among the others of its task, step and kind, "

const runsAtACutText = "At a cut the route reads the runs, the plan and the attestations as Dispatch held them then, from the values that " +
	"each write of a run, a plan or an attestation recorded with its time: a run first written after the cut is not there, and an end, a result " +
	"or any other value written after it is left as it was before that write. A taken run is there from its start, or from the import that " +
	"brought it to Dispatch, and one that an import carried on is its record of the older form until Dispatch accepted its report, " +
	"without ended_at, model and result where its launch had ended by then or is retired now, or where the run has more than one launch now. " +
	"Its report is there from the time Dispatch accepted it, and a launch's end from its own time. No record gives the time of " +
	"the rest of a taken run, so a past answer leaves those members out of that run and never gives the present value for them: model where " +
	"the run has one; result where the run has a report by then, has no launch or its launch is retired now; for a run with a launch and no report by then, " +
	"session, agent, type, start_commit, repo and pull_request, and with more than one launch model, ended_at and result too; and for a run " +
	"whose report has no time of its own, report, summary, end_commit, rating, rating_reason, repo, pull_request and result. " +
	"Dispatch keeps no history of the sessions that hold an issue's roles, so a past answer has no holders and no holders_revision. " +
	"include=conversation_sessions is 400 AS_OF_NOT_SERVED at a cut. An issue made after the cut is 404 ISSUE_NOT_FOUND. " +
	"What the caller may see is decided by what they may see now."
