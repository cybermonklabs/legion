package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/steps",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "The tasks of the issue's workflow and the runs of their steps: {issue, tasks: [{task, document, needs, planned?, child_issue?, steps}]}. " + hiddenRunText + continuedRunText + "The tasks of the issue's newest plan come first, in the plan's order, whether a step of them ran or not: document is the plan's {artifact_id, version}, or null for a plan with no document; needs is the ids of the tasks of that plan the task needs, as the plan's node records them, less each need of an issue the caller cannot see ([] for a task with no other), and null where the node recorded none: a daemon of the release before wrote that plan, or a Dispatch of the release before took the write and dropped its needs, which no later write at the same version puts back; planned is each step the plan gives it, {step, name, state}: its place from 1, its role or role:key (each step of a word that joins steps with + at a place of its own), and where it stands among the records of the plan's own run of the issue (its generation) - not started where none of them is a run of it, running while its newest run there has no end, and that run's result once it has one; child_issue is the issue that plan binds the task to, whose own steps and close hold its work, absent for a task bound to no issue and for a child issue the caller cannot see. Then each other task with a run, in the order of its first run, with null document and needs and no planned. The read takes the plan node and the runs alone, and reads no document. Each task's runs come in the order they ran, each step {id, issue, task, step, kind, role, type, agent, session, model, set_model, answers, profile, generation, attempt, started_at, ended_at, result, returned_to, report, rating, rating_reason, experiment, variant, start_commit, end_commit, fix_check, repo, pull_request, plan_document}. plan_document is the plan's {artifact_id, version} in force when the run started, or null if its generation has no plan made by that start or that plan has no document; a run with no start takes the newest plan of its generation. The attempt is its place among the issue's runs of the same task, step and kind from 1, rating and rating_reason a retro's alone, experiment and variant the experiment a draw put the issue in and the variant it drew there, start_commit and end_commit the commits the task's head was at when the run started and when it ended, fix_check, a step's alone, the block id of the CI check a fix run fixes, and repo and pull_request the pull request the run worked on, its repository as owner/name and its number, each null where the record holds none. model is the model that answered the agent last, and set_model the model its role set, \"\" for none. answers lists each model that answered, each {model, calls}, null where the record does not know them, and [] for a run with no call. profile is the role profile the launch of the run's agent ran (Legion's legacy or rebuilt), which the run's end names, null where the record names none. A closed issue's read too, an issue with no plan and no run reads with tasks [], and a key no issue carries is 404 NOT_FOUND, as the issue's own read answers it.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listIssueSteps(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}/step-tasks"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: model.IssueSteps{}},
})
