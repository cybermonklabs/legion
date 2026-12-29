//go:build testhooks

package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestARaiseRefusesEachLaunchWriteBeforeItCommits: each write of a run's launch that the Legion
// daemon's client sends is refused whole by a raise that lands after the write's first check
// (requireARaiseRefusesEach): the binding of a step run's launch to its worker, that launch's
// retirement and its cancel; the confirmation of a task's launch before its worker has a session,
// for which Dispatch reads the default branch's head from GitHub, rolls its first transaction back
// to read the repository's identity there, and writes in a second; the confirmation again with the
// worker's session; the task launch's retirement for a checkout mismatch; and the two execution
// observations, the model of a launch on the daemon's own issue and the end of a launch that its
// team runs on another project's issue.
func TestARaiseRefusesEachLaunchWriteBeforeItCommits(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	rig := newFenceRigOn(t, testServerOptions{
		settle: time.Hour, files: memory, app: &auth.AppConfig{ClientID: "Iv1.fence", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.serve}),
	})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)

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
	stored := func(request func(t *testing.T) *http.Request) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			wantStatus(t, "the launch the write needs, stored at fence 2", rig.serve(request(t)), http.StatusOK)
		}
	}

	own := tasksOf(rig.issues[fenceTestProject], fenceTestProject)
	step := uuid.NewString()
	stored(write(http.MethodPut, "/api/v2/issues/"+own.issue.Key+"/steps/"+step, implementerStart(daemonSessionOf(fenceTestProject))))(t)
	stepLaunch := launchOf(own.issue.Key, step)
	bindStep := write(http.MethodPut, stepLaunch+durableReportBind,
		report.Binding{Session: "ses-a-deposed-implementer", Start: 1, BindingID: uuid.NewString()})

	repo := own.architectureRepo(t)
	own.serveRepositoryRead(repo)
	own.setPlan(t, map[string]any{"id": "work", "role": "implementer", "workspace": "worktree"})
	run := uuid.NewString()
	attempt := own.take(t, "work", run)
	taskLaunch := launchOf(own.issue.Key, attempt)
	binding := report.Binding{TeamRun: run, BindingID: uuid.NewString(), ReadinessRevision: own.launchRevision(t, attempt),
		AgentKey: "implementer", Repository: repo}
	confirm := write(http.MethodPut, taskLaunch+durableReportBind, binding)
	withWorker := binding
	withWorker.Session, withWorker.Revision = "ses-a-deposed-task-worker", shaOne
	confirmWorker := write(http.MethodPut, taskLaunch+durableReportBind, withWorker)
	model := "anthropic/claude-opus-5"

	source := rig.issues[fenceOtherProject]
	tasksOf(source, fenceOtherProject).setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, rig.handler, fenceOtherProject, "acme/source")
	team := tasksOf(createdIssue(t, "file the team's own issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fenceTestProject, "title": "The work of a team on another project's issue", "force": true,
	})).Key, fenceTestProject)
	teamRun := activateTaskTeam(t, team)
	outside := tasksOf(source, fenceTestProject)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the other project's task",
		outside.call(t, http.MethodPost, "/tasks/work/take", outside.daemon,
			outsideTaskTakeBody(team.issue.Key, teamRun, outside.revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	const outsideWorker = "ses-a-deposed-outside-worker"
	outsideBinding := outside.confirm(t, grant.Attempt, teamRun, tourBearer(outsideWorker))

	const launch = "/api/v2/issues/{key}/runs/{run}/launches/{number}"
	rig.requireARaiseRefusesEach(t, memory, []fenceRouteWrite{
		{route: "PUT " + launch, request: bindStep},
		{route: "DELETE " + launch, before: stored(bindStep), request: write(http.MethodDelete, stepLaunch, nil)},
		{route: "DELETE " + launch, also: "a cancel", request: write(http.MethodDelete, stepLaunch+"?cancel=true", nil)},
		{route: "PUT " + launch, also: "a task's launch", request: confirm},
		{route: "PUT " + launch, also: "a task launch's worker", before: stored(confirm), request: confirmWorker},
		{route: "DELETE " + launch, also: "a checkout mismatch", request: func(t *testing.T) *http.Request {
			request := rig.daemonWrite(t, http.MethodDelete, taskLaunch+"?result="+report.CheckoutMismatch, 2, nil)
			request.Header.Set("X-Dispatch-Task-Binding", binding.BindingID)
			return request
		}},
		{route: "PUT " + launch + "/execution", before: stored(confirmWorker), request: write(http.MethodPut, taskLaunch+"/execution",
			report.LaunchExecution{TeamRun: run, BindingID: binding.BindingID, ExecutionModel: &model})},
		{route: "PUT " + launch + "/execution", also: "the end of another project's launch", request: write(http.MethodPut,
			launchOf(source, grant.Attempt)+"/execution", report.LaunchExecution{TeamRun: teamRun, BindingID: outsideBinding,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: outsideWorker, Generation: 1, At: stepEnd}})},
	})
}
