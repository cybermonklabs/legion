package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func defaultDependencyIssue(t *testing.T, tour *routeTour) taskWorkflowRig {
	t.Helper()
	issue := tour.issue(t)
	return taskWorkflowRig{tour, issue, outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
}

func defaultTaskSlot(t *testing.T, rig taskWorkflowRig, task string) workflowstore.TaskSlot {
	t.Helper()
	for _, slot := range readDependencyWorkflow(t, rig).Tasks {
		if slot.ID == task && !slot.Cancelled {
			return slot
		}
	}
	t.Fatalf("%s has no selected slot for %s", rig.issue.Key, task)
	return workflowstore.TaskSlot{}
}

func TestPlanDependencySelectsOriginalDocumentlessTask(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	source := defaultDependencyIssue(t, tour)
	waiter := defaultDependencyIssue(t, tour)
	source.setPlan(t, graphTask("work"))
	ref := "dispatch://" + source.issue.Key + "/tasks/default/work"
	local := "dispatch://" + waiter.issue.Key + "/tasks/default/work"
	waiter.setPlan(t, graphTask("work"), graphTask("wait", ref), graphTask("wait-local", local))
	selected := readDependencyWorkflow(t, waiter)
	if selected.Plan == nil || len(selected.Plan.Tasks) != 3 || len(selected.Plan.Tasks[1].QualifiedNeeds) != 1 {
		t.Fatalf("expected one canonical need for %s, got %+v", ref, selected.Plan)
	}
	if need := selected.Plan.Tasks[1].QualifiedNeeds[0]; need.Reference != ref || need.Issue != source.issue.Key || need.TaskKey != "default/work" {
		t.Fatalf("canonical need = %+v, want %s and its original default/work key", need, ref)
	}
	reportWork := func(rig taskWorkflowRig) string {
		t.Helper()
		team := uuid.NewString()
		attempt := rig.take(t, "work", team)
		worker := rig.worker(t, "session-default-"+strings.ToLower(rig.issue.Key))
		binding := rig.confirm(t, attempt, team, worker)
		wantStatus(t, "report work in "+rig.issue.Key, rig.submit(t, attempt, binding, worker,
			report.Facts{Summary: "Finished", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
		return attempt
	}
	reportWork(waiter)
	if slot := defaultTaskSlot(t, waiter, "wait-local"); !slot.Ready {
		t.Fatalf("the qualified local need did not use the original local result: %+v", slot)
	}
	if slot := defaultTaskSlot(t, waiter, "wait"); slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("a same-slug local result satisfied the foreign need: %+v", slot)
	}
	original := reportWork(source)
	slot := defaultTaskSlot(t, waiter, "wait")
	if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != source.issue.Key ||
		slot.DependencyInputs[0].TaskKey != "default/work" || slot.DependencyInputs[0].Attempt != original {
		t.Fatalf("wait slot = %+v, want current original attempt %s from %s/default/work", slot, original, source.issue.Key)
	}
}

func TestPlanDependencyRefusesUnavailableDocumentlessTasks(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	source := defaultDependencyIssue(t, tour)
	waiter := defaultDependencyIssue(t, tour)
	documented := newDependencyPlanIssue(t, tour, "work")
	source.setPlan(t, graphTask("work"))
	waiter.setPlan(t, graphTask("work"))
	initial := readDependencyWorkflow(t, waiter).Plan
	if initial == nil || len(initial.Tasks) != 1 {
		t.Fatalf("expected the waiter's original selection, got %+v", initial)
	}
	refuse := func(ref string) {
		t.Helper()
		response := waiter.call(t, http.MethodPut, "/plans/"+uuid.NewString(), waiter.daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{graphTask("work"), graphTask("wait", ref)},
		})
		assertPlanDependencyRefusal(t, response, ref)
		if current := readDependencyWorkflow(t, waiter).Plan; current == nil || current.ID != initial.ID {
			t.Fatalf("refused need %s changed the selected plan: %+v", ref, current)
		}
	}
	refuse("dispatch://" + source.issue.Key + "/tasks/default/missing")
	refuse("dispatch://" + source.issue.Key + "/tasks/default/work/extra")
	refuse("dispatch://" + source.issue.Key + "/tasks/default/%77ork")
	refuse("dispatch://" + documented.issue.Key + "/tasks/default/work")
	ctx := t.Context()
	tx, err := tour.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	project := legionProjectOf(source.issue.Key)
	if _, _, err := access.SetOwner(ctx, tx, tour.served.deps.Events, project, "alice", actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, tour.served.deps.Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refuse("dispatch://" + source.issue.Key + "/tasks/default/work")
}

func TestPlanDependencyKeepsRemovedDocumentlessWait(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	source := defaultDependencyIssue(t, tour)
	waiter := defaultDependencyIssue(t, tour)
	source.setPlan(t, graphTask("work"), graphTask("independent"))
	ref := "dispatch://" + source.issue.Key + "/tasks/default/work"
	waiter.setPlan(t, graphTask("wait", ref))
	reverse := "dispatch://" + waiter.issue.Key + "/tasks/default/wait"
	write := func(rig taskWorkflowRig, tasks ...map[string]any) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": tasks,
		})
	}
	assertPlanDependencyRefusal(t, write(source, graphTask("work", reverse), graphTask("independent")), "cycle")
	wantStatus(t, "remove the original default task", write(source, graphTask("independent")), http.StatusOK)
	if slot := defaultTaskSlot(t, waiter, "wait"); slot.Ready {
		t.Fatalf("removing the default task released the waiter: %+v", slot)
	}
	plan := readDependencyWorkflow(t, waiter).Plan
	if plan == nil || len(plan.Tasks) != 1 || len(plan.Tasks[0].QualifiedNeeds) != 1 || plan.Tasks[0].QualifiedNeeds[0].Reference != ref {
		t.Fatalf("the removal lost the original qualified need: %+v", plan)
	}
	newWaiter := defaultDependencyIssue(t, tour)
	assertPlanDependencyRefusal(t, write(newWaiter, graphTask("wait", ref)), ref)
	var notices int
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select count(*) from events e join delivery_intents d on d.event_id = e.id
		where e.issue_key = $1 and e.type = 'comment.created' and d.target = $2
		  and e.payload->>'body' like '%' || $3 || '%'
	`, waiter.issue.Key, "role:"+legionRoleTokenOf(waiter.issue.Key, "architect"), ref).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("durable notices for the removed default task = %d, err=%v, want 1", notices, err)
	}
}
