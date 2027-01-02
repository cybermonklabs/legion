//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type TaskWorkflowRig struct {
	*RouteTour
	Issue  apitest.TourIssue
	Daemon TourCaller
}

func NewTaskWorkflowRig(t *testing.T) TaskWorkflowRig {
	t.Helper()
	var tour *RouteTour
	var issue apitest.TourIssue
	if fixture := taskWorkflowTemplate; fixture != nil && !t.Failed() && pmdoc.ServedSchema() == fixture.schema {
		tour, issue = fixture.open(t)
	} else {
		tour = NewRouteTour(t)
		issue = tour.Issue(t)
	}
	return TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
}

// NewTaskWorkflowRigOnStore serves task workflow routes on the supplied database.
func NewTaskWorkflowRigOnStore(t *testing.T, database *store.Store) TaskWorkflowRig {
	t.Helper()
	tour := newRouteTourOnStore(t, nil, nil, database)
	issue := tour.Issue(t)
	return TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
}

func (rig TaskWorkflowRig) ServeTaskPullIdentity(repo string, number int) {
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	rig.ServeRepositoryRead(repo)
	rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"id": pullID, "number": number, "base": map[string]any{
			"repo": map[string]any{"id": repositoryID, "full_name": repo},
		}})
	})
}

// serveRepositoryRead answers GitHub's repository read of repo with the fixtures' repository id
// (testPullIDs), so a later write of repo as a project's default repository records that id for
// the project the way production does (recordProjectRepository, attributionHeld).
func (rig TaskWorkflowRig) ServeRepositoryRead(repo string) {
	repositoryID, _ := apitest.TestPullIDs(repo, 0)
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"id": apitest.TourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"pull_requests": "read", "metadata": "read"}})
	})
	rig.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation), func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": repo, "default_branch": "main"})
	})
}

func (rig TaskWorkflowRig) RequestFor(t *testing.T, method, path string, caller TourCaller, body any) *http.Request {
	t.Helper()
	request := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: "/api/v2/issues/" + rig.Issue.Key + path}}), TourRequest{As: caller, Body: body}, "")
	request.Header.Set(report.TaskReturnModeHeader, report.GroupedTaskReturnMode)
	return request
}

func (rig TaskWorkflowRig) Call(t *testing.T, method, path string, caller TourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(rig.RequestFor(t, method, path, caller, body))
}

func (rig TaskWorkflowRig) SetPlan(t *testing.T, tasks ...map[string]any) {
	t.Helper()
	apitest.WantStatus(t, "register task-form plan", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 1, "tasks": tasks,
	}), http.StatusOK)
}

func (rig TaskWorkflowRig) Snapshot(t *testing.T) apitest.TaskWorkflowSnapshot {
	t.Helper()
	return apitest.DecodeBody[apitest.TaskWorkflowSnapshot](t, apitest.WantStatus(t, "read the intended issue's workflow", rig.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK))
}

// KeepStatementPlans makes each connection to the rig's database plan a statement once and keep
// that plan. By default PostgreSQL can plan a statement again at each call, and the read of a task
// workflow takes longer to plan than to run.
func (rig TaskWorkflowRig) KeepStatementPlans(t *testing.T) {
	t.Helper()
	conn := apitest.ConnectOwn(t, rig.Database)
	if _, err := conn.Exec(t.Context(), "alter database "+pgx.Identifier{conn.Config().Database}.Sanitize()+
		" set plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("keep the plan of each statement: %v", err)
	}
	rig.Database.Pool.Reset()
}

// HeldWorkflow reads the issue's task workflow, holds the answer to the route's schema and decodes it
// into the type that the route declares. The attempts come from the snapshot inside that type: if the
// type declares attempts of its own, the decoder fills those and leaves the workflow's empty.
func (rig TaskWorkflowRig) HeldWorkflow(t *testing.T, contract *TourContract) workflowstore.TaskWorkflow {
	t.Helper()
	response := apitest.WantStatus(t, "read the issue's task workflow",
		rig.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK)
	contract.Hold(t, rig.RequireMounted(t, http.MethodGet, "/issues/{key}/workflow"), response)
	workflow := *apitest.DecodeBody[legion.IssueWorkflowReadForTest](t, response).TaskWorkflow
	workflow.Attempts = apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, response).Attempts
	return workflow
}

func (rig TaskWorkflowRig) Revision(t *testing.T, task string) int64 {
	t.Helper()
	for _, record := range rig.Snapshot(t).Tasks {
		if record.ID == task && record.ReadinessRevision > 0 {
			return record.ReadinessRevision
		}
	}
	t.Fatalf("workflow snapshot has no readiness revision for %q", task)
	return 0
}

func (rig TaskWorkflowRig) Take(t *testing.T, task, team string) string {
	t.Helper()
	response := apitest.WantStatus(t, "take "+task, rig.Call(t, http.MethodPost, "/tasks/"+task+"/take", rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task))), http.StatusOK)
	result := apitest.DecodeBody[apitest.TaskTakeResult](t, response)
	if result.Attempt == "" || result.TeamRun != team {
		t.Fatalf("take %s returned %+v, want an attempt for team %s", task, result, team)
	}
	return result.Attempt
}

func (rig TaskWorkflowRig) Worker(t *testing.T, name string) TourCaller {
	t.Helper()
	caller := NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects, answer.Session = []string{core.LegionProjectOfForTest(rig.Issue.Key)}, name
	rig.BrokerSays(name, answer)
	return TourCaller{Token: name, Broker: caller}
}

func (rig TaskWorkflowRig) LaunchRevision(t *testing.T, attempt string) int64 {
	t.Helper()
	for _, task := range rig.Snapshot(t).Tasks {
		if task.Attempt == attempt {
			return task.ReadinessRevision
		}
	}
	t.Fatalf("no current task for %s", attempt)
	return 0
}

func (rig TaskWorkflowRig) RequireLaunchReady(t *testing.T, attempt string, ready bool) {
	t.Helper()
	for _, task := range rig.Snapshot(t).Tasks {
		if task.Attempt == attempt {
			if task.LaunchReady == nil || *task.LaunchReady != ready {
				t.Fatalf("held attempt %s launch_ready = %v, want an explicit %t", attempt, task.LaunchReady, ready)
			}
			return
		}
	}
	t.Fatalf("no held attempt %s", attempt)
}

func (rig TaskWorkflowRig) Confirm(t *testing.T, attempt, team string, worker TourCaller) string {
	t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm launch "+attempt, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding,
		"readiness_revision": rig.LaunchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}

func (rig TaskWorkflowRig) ReportRequest(t *testing.T, attempt string, caller TourCaller, body any, key string) *http.Request {
	t.Helper()
	request := rig.RequestFor(t, http.MethodPut, "/runs/"+attempt+"/reports", caller, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

func (rig TaskWorkflowRig) Submit(t *testing.T, attempt, binding string, caller TourCaller, facts report.Facts) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(rig.ReportRequest(t, attempt, caller, report.Submission{Launch: 1, BindingID: binding, Facts: facts}, uuid.NewString()))
}

const TaskLaunchNoticePattern = "/issues/{key}/runs/{run}/launches/{number}/notices"

func TaskLaunchNoticeRequest(t *testing.T, tour *RouteTour, issue apitest.TourIssue, read bool) TourRequest {
	t.Helper()
	return taskLaunchNoticeRequest(t, tour, issue, "session-task-launch-notice", read)
}

func taskLaunchNoticeRequest(t *testing.T, tour *RouteTour, issue apitest.TourIssue, workerSession string, read bool) TourRequest {
	t.Helper()
	daemon := OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
	rig := TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: daemon}
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, workerSession)
	attempt := rig.Take(t, "work", team)
	binding := rig.Confirm(t, attempt, team, worker)
	request := TourRequest{
		Path:   map[string]string{"key": issue.Key, "run": attempt, "number": "1"},
		As:     daemon,
		Body:   report.TaskLaunchNotice{Task: "default/work", NoticeKey: "design-news:" + binding + ":spec@5", Text: "The approved design changed."},
		Header: http.Header{"X-Dispatch-Task-Session": {worker.Token}, "X-Dispatch-Task-Team": {team}, "X-Dispatch-Task-Binding": {binding}},
	}
	if read {
		apitest.WantStatus(t, "seed the approval notice to read",
			tour.Send(t, tour.RequireMounted(t, http.MethodPost, TaskLaunchNoticePattern), request, ""), http.StatusOK)
	}
	return request
}

func (tour *RouteTour) CreateTaskLaunchNotice(t *testing.T, issue apitest.TourIssue) *httptest.ResponseRecorder {
	t.Helper()
	tour.Routes = tourRouteIndex(tour.Served)
	request := TaskLaunchNoticeRequest(t, tour, issue, false)
	return tour.Send(t, tour.RequireMounted(t, http.MethodPost, TaskLaunchNoticePattern), request, "")
}

func ManualOutsideTask(t *testing.T) (TaskWorkflowRig, TaskWorkflowRig, string, func() string) {
	t.Helper()
	source := NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	taker, team := ActiveTaskTeam(t, source.RouteTour)
	take := func() string {
		t.Helper()
		body := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the task from its backlog source",
			source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon, body), http.StatusOK))
		return grant.Attempt
	}
	return source, taker, team, take
}
