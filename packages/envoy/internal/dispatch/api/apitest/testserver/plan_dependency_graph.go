//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type DependencyPlanIssue struct {
	TaskWorkflowRig
	Plan string
}

func NewDependencyPlanIssue(t *testing.T, tour *RouteTour, tasks ...string) DependencyPlanIssue {
	t.Helper()
	project := tour.Project(t)
	var spec strings.Builder
	spec.WriteString("## Prose\n\nThis passage is not a task.\n\n")
	var planTasks []map[string]any
	for _, task := range tasks {
		spec.WriteString(":::plan_task{#" + task + "}\nCarry out " + task + ".\n:::\n\n")
		planTasks = append(planTasks, apitest.GraphTask(task))
	}
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": "Dependency plan", "spec": spec.String(),
	}, "alice")
	issue := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create issue with task blocks", created, http.StatusCreated))
	AwaitSettled(t, tour.Database, issue.Document)
	rig := DependencyPlanIssue{TaskWorkflowRig{tour, issue, OutageByItsDaemon(t, tour, project, nil).As}, uuid.NewString()}
	apitest.WantStatus(t, "select independent tasks", tour.Serve(rig.Selection(t, rig.Plan, 1, planTasks...)), http.StatusOK)
	return rig
}

func (rig DependencyPlanIssue) Selection(t *testing.T, id string, generation int, tasks ...map[string]any) *http.Request {
	return rig.selectionOver(t, "v2", id, generation, 1, tasks...)
}

func (rig DependencyPlanIssue) SelectionOverV1(t *testing.T, id string, generation int, tasks ...map[string]any) *http.Request {
	return rig.selectionOver(t, "v1", id, generation, 1, tasks...)
}

func (rig DependencyPlanIssue) VersionSelection(t *testing.T, id string, generation, version int, tasks ...map[string]any) *http.Request {
	return rig.selectionOver(t, "v2", id, generation, version, tasks...)
}

func (rig DependencyPlanIssue) selectionOver(t *testing.T, api, id string, generation, version int, tasks ...map[string]any) *http.Request {
	t.Helper()
	return rig.requestOver(t, api, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
		"source": "owner", "artifact_id": rig.Issue.Document, "version": version, "generation": generation, "tasks": tasks,
	})
}

func (rig DependencyPlanIssue) Need(task string) string {
	return "dispatch://" + rig.Issue.Key + "/spec#b-" + task
}

func (rig DependencyPlanIssue) AssertSelected(t *testing.T, want string) {
	t.Helper()
	plan, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || plan == nil || plan.ID != want {
		t.Fatalf("selected plan for %s = %+v, %v, want %s", rig.Issue.Key, plan, err, want)
	}
}

func (rig DependencyPlanIssue) AssertSelectedVersion(t *testing.T, want int) {
	t.Helper()
	plan, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || plan == nil || plan.ID != rig.Plan || plan.Document == nil || plan.Document.Version != want {
		t.Fatalf("selected plan for %s = %+v, %v, want %s version %d", rig.Issue.Key, plan, err, rig.Plan, want)
	}
}

func MakeDependencyNoticeProjectPrivate(t *testing.T, tour *RouteTour, project string) {
	t.Helper()
	ctx := t.Context()
	apitest.AccessWrite(t, tour.Database, "make the source's project private", func(tx pgx.Tx) error {
		actor := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, actor.ID, actor); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, model.ProjectPrivate, actor); err != nil {
			return err
		}
		return nil
	})
}

func SetIssueBlockers(t *testing.T, tour *RouteTour, issue string, blockers ...string) {
	t.Helper()
	apitest.WantStatus(t, "set the blockers of "+issue, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"blocked_by": append([]string{}, blockers...)}, "alice"), http.StatusOK)
}

func ReadDependencyWorkflow(t *testing.T, rig TaskWorkflowRig) api.IssueWorkflowSnapshotForTest {
	t.Helper()
	return apitest.DecodeBody[api.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read current task dependency evidence",
		rig.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK))
}

func SelectedDependencyTaskPath(t *testing.T, rig DependencyPlanIssue, taskID string) string {
	t.Helper()
	for _, task := range rig.Snapshot(t).Plan.Tasks {
		if task.ID == taskID && task.BlockID != "" {
			return url.PathEscape(task.BlockID)
		}
	}
	t.Fatalf("selected plan of %s has no block identity for %s", rig.Issue.Key, taskID)
	return ""
}
