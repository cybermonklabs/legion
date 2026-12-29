//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func fenceLaunchRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	rig, memory := newFenceRowsRig(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.fence", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.serve}),
	})

	atFence2 := &routeTour{github: github, handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.Header.Get("Authorization"), fenceDaemonTokenOf(fenceTestProject)) {
			r.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/2")
		}
		rig.handler.ServeHTTP(w, r)
	})}
	tasksOf := func(issue, daemonOf string) taskWorkflowRig {
		return taskWorkflowRig{routeTour: atFence2, issue: tourIssue{Key: issue},
			daemon: tourCaller{Token: fenceDaemonTokenOf(daemonOf), Broker: rig.caller}}
	}
	launchOf := func(issue, run string) string { return "/api/v2/issues/" + issue + "/runs/" + run + "/launches/1" }
	write := func(method, path string, body any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request { return rig.daemonWrite(t, method, path, 2, body) }
	}
	file := func(t *testing.T, title string) string {
		t.Helper()
		return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fenceTestProject, "title": title, "force": true,
		})).Key
	}

	var issue, step string
	begin := func(t *testing.T) {
		t.Helper()
		issue, step = file(t, "the issue of a step"), uuid.NewString()
		wantStatus(t, "the step at fence 2", rig.serve(rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+step, 2,
			implementerStart(daemonSessionOf(fenceTestProject)))), http.StatusOK)
	}
	bindStep := func(t *testing.T) *http.Request {
		return rig.daemonWrite(t, http.MethodPut, launchOf(issue, step)+durableReportBind, 2,
			report.Binding{Session: "ses-a-deposed-implementer", Start: 1, BindingID: uuid.NewString()})
	}
	bound := func(t *testing.T) {
		t.Helper()
		begin(t)
		wantStatus(t, "the step's launch at fence 2", rig.serve(bindStep(t)), http.StatusOK)
	}
	endStep := func(query string) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodDelete, launchOf(issue, step)+query, 2, nil)
		}
	}

	taken := func(issue string) (string, report.Binding) {
		task := tasksOf(issue, fenceTestProject)
		repo, team := task.architectureRepo(t), uuid.NewString()
		task.serveRepositoryRead(repo)
		task.setPlan(t, map[string]any{"id": "work", "role": "implementer", "workspace": "worktree"})
		attempt := task.take(t, "work", team)
		return attempt, report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: task.launchRevision(t, attempt),
			AgentKey: "implementer", Repository: repo}
	}
	own, misplaced := rig.issues[fenceTestProject], file(t, "the issue whose worker finds another checkout")
	attempt, binding := taken(own)
	misplacedAttempt, misplacedBinding := taken(misplaced)
	withWorker := binding
	withWorker.Session, withWorker.Revision = "ses-a-deposed-task-worker", shaOne
	model := "anthropic/claude-opus-5"

	source := rig.issues[fenceOtherProject]
	tasksOf(source, fenceOtherProject).setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, rig.handler, fenceOtherProject, "acme/source")
	team := tasksOf(file(t, "the work of a team on another project's issue"), fenceTestProject)
	teamRun := activateTaskTeam(t, team)
	outside := tasksOf(source, fenceTestProject)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the other project's task",
		outside.call(t, http.MethodPost, "/tasks/work/take", outside.daemon,
			outsideTaskTakeBody(team.issue.Key, teamRun, outside.revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	const outsideWorker = "ses-a-deposed-outside-worker"
	outsideBinding := outside.confirm(t, grant.Attempt, teamRun, tourBearer(outsideWorker))

	leaves := func(run *string, condition string) func(*testing.T, *httptest.ResponseRecorder) {
		return func(t *testing.T, response *httptest.ResponseRecorder) {
			t.Helper()
			if rows := countRows(t, rig.database, `select count(*) from workflow_run_launches where run_id = $1 and launch = 1 and `+condition, *run); rows != 1 {
				t.Errorf("the admitted launch write left %d rows with %s, want one: %s", rows, condition, response.Body.String())
			}
		}
	}
	const launch = "/api/v2/issues/{key}/runs/{run}/launches/{number}"
	return rig, memory, []fenceRouteWrite{
		{route: "PUT " + launch, before: begin, request: bindStep, admitted: leaves(&step, `session = 'ses-a-deposed-implementer' and not retired`)},
		{route: "DELETE " + launch, before: bound, request: endStep(""), admitted: leaves(&step, `retired`)},
		{route: "DELETE " + launch, also: "a cancel", before: bound, request: endStep("?cancel=true"), admitted: leaves(&step, `retired`)},
		{route: "DELETE " + launch, also: "a downgrade's retirement", before: bound, request: endStep("?downgrade=true"), admitted: leaves(&step, `retired`)},
		{route: "DELETE " + launch, also: "a downgrade's seal of an absent launch", before: begin, request: endStep("?downgrade=true"),
			admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
				if seals := countRows(t, rig.database, `select count(*) from workflow_run_launch_seals where run_id = $1 and launch = 1`, step); seals != 1 {
					t.Errorf("the admitted downgrade left %d seals of the absent launch, want one: %s", seals, response.Body.String())
				}
			}},
		{route: "PUT " + launch, also: "a task's launch", request: write(http.MethodPut, launchOf(own, attempt)+durableReportBind, binding),
			admitted: leaves(&attempt, `binding_id is not null and placement->>'repository_id' is not null and not retired`)},
		{route: "PUT " + launch, also: "a task launch's worker", request: write(http.MethodPut, launchOf(own, attempt)+durableReportBind, withWorker),
			admitted: leaves(&attempt, `session = 'ses-a-deposed-task-worker' and not retired`)},
		{route: "PUT " + launch + "/execution", request: write(http.MethodPut, launchOf(own, attempt)+"/execution",
			report.LaunchExecution{TeamRun: binding.TeamRun, BindingID: binding.BindingID, ExecutionModel: &model}),
			admitted: leaves(&attempt, `execution_model = 'anthropic/claude-opus-5'`)},
		{route: "DELETE " + launch, also: "a checkout mismatch", before: func(t *testing.T) {
			wantStatus(t, "the task's launch at fence 2", rig.serve(rig.daemonWrite(t, http.MethodPut,
				launchOf(misplaced, misplacedAttempt)+durableReportBind, 2, misplacedBinding)), http.StatusOK)
		}, request: func(t *testing.T) *http.Request {
			request := rig.daemonWrite(t, http.MethodDelete, launchOf(misplaced, misplacedAttempt)+"?result="+report.CheckoutMismatch, 2, nil)
			request.Header.Set("X-Dispatch-Task-Binding", misplacedBinding.BindingID)
			return request
		}, admitted: leaves(&misplacedAttempt, `retired and end_result = 'checkout_mismatch'`)},
		{route: "PUT " + launch + "/execution", also: "the end of another project's launch", request: write(http.MethodPut,
			launchOf(source, grant.Attempt)+"/execution", report.LaunchExecution{TeamRun: teamRun, BindingID: outsideBinding,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: outsideWorker, Generation: 1, At: stepEnd}}),
			admitted: leaves(&grant.Attempt, `scope_end->>'kind' = 'stopped' and ended_at is not null`)},
	}
}
