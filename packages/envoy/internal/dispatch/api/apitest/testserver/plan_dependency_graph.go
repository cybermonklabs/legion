//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	return rig.VersionSelection(t, id, generation, 1, tasks...)
}

func (rig DependencyPlanIssue) VersionSelection(t *testing.T, id string, generation, version int, tasks ...map[string]any) *http.Request {
	t.Helper()
	return rig.RequestFor(t, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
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
	tx, err := tour.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// OnRequestPool serves tour's database from a second server, each of whose requests runs under row security and sees the public projects alone.
func OnRequestPool(t *testing.T, tour *RouteTour) *RouteTour {
	t.Helper()
	deps := *api.ServerDepsForTest(tour.Served)
	deps.Store, deps.System = storetest.Request(t, tour.Database), tour.Database
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, store.WithSystemWork(t.Context()), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(SeeingPublicProjects(t, r.Context(), tour)))
	})
	return &RouteTour{Handler: handler, Database: tour.Database, Served: served, BrokerTokens: tour.BrokerTokens}
}

func SeeingPublicProjects(t *testing.T, ctx context.Context, tour *RouteTour) context.Context {
	t.Helper()
	var public []string
	if err := tour.Database.Pool.QueryRow(ctx, `select coalesce(array_agg(key), '{}') from projects where visibility = 'public'`).Scan(&public); err != nil {
		t.Errorf("read the public projects: %v", err)
	}
	return store.WithViewer(ctx, store.Viewer{Sees: public, Open: true})
}

func RequireHiddenRow(t *testing.T, limited *RouteTour, issue string) {
	t.Helper()
	var rows int
	if err := api.ServerDepsForTest(limited.Served).Store.Pool.QueryRow(SeeingPublicProjects(t, t.Context(), limited),
		`select count(*) from issues where key = $1`, issue).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a request's own select of %s gave %d rows, %v; want none", issue, rows, err)
	}
}

// CloseVerified closes issue, marks its close verified and returns the event that proves it.
func CloseVerified(t *testing.T, tour *RouteTour, issue string) string {
	t.Helper()
	apitest.WantStatus(t, "close "+issue, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]string{"status": "done"}, "alice"), http.StatusOK)
	var evidence string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		update events set payload = payload || jsonb_build_object(
			'close', jsonb_build_object('disposition', 'verified', 'request_id', gen_random_uuid(), 'actor', actor))
		where id = (select max(id) from events where issue_key = $1 and type = 'issue.closed')
		returning id::text`, issue).Scan(&evidence); err != nil {
		t.Fatalf("mark the close of %s verified: %v", issue, err)
	}
	return evidence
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
