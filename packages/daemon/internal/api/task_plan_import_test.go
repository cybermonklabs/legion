package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const taskImportPendingMessage = "the daemon has not finished importing the task workflow of LEGION-208 into Dispatch, so register_plan recorded nothing; call register_plan again in a few minutes"

// TestRegisterPlanWaitsForThePendingTaskImport registers plans while the task workflow import of the
// architect's tree is pending: one for the tree's root, one for a child that the daemon has not
// recorded, and one for each child that ran and was then moved to triage or to icebox, which the daemon
// records. A plan in Dispatch leaves no row in the store, and the guard of a rollback past
// 20261228153458_task_workflow_imports counts an issue still in the workflow only once its import is
// done, and counts no issue in triage or icebox (docs/rollbacks/20261228153458_task_workflow_imports.md).
// So register_plan must refuse each plan while the import is pending, send no plan write to Dispatch,
// and register each plan once it is done.
func TestRegisterPlanWaitsForThePendingTaskImport(t *testing.T) {
	t.Parallel()
	const (
		root     = typedPlanIssue
		child    = "LEGION-209"
		importID = "5d0c6b38-8a4e-4f0e-9a51-2f7c3e1b9d42"
	)
	h, _, statuses := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	parent := root
	statuses.issues = map[string]dispatch.Issue{
		root:  {Key: root, Status: "todo", LastSeq: 7},
		child: {Key: child, Status: "backlog", Parent: &parent},
	}
	statuses.giveAuthoredPlan(planDoc, 4, authoredPlanBlock("a", "implementer"))
	statuses.giveAuthoredPlan(childDoc, 1, authoredPlanBlock("a", "implementer"))
	stagePendingImport(t, h, root, importID)
	type registration struct {
		name, issue, document string
		version               int
	}
	plans := []registration{{"the tree's root", root, planDoc, 4}, {"a child the daemon has not recorded", child, childDoc, 1}}
	for _, moved := range []struct{ key, status, document string }{
		{"LEGION-210", "triage", "8d3f2e6a-4e9f-4b7c-9ea3-5f6a7b8c9d02"},
		{"LEGION-211", "icebox", "9e4a3f7b-5fa0-4c8d-8fb4-6a7b8c9d0e13"},
	} {
		statuses.issues[moved.key] = dispatch.Issue{Key: moved.key, Status: moved.status, Parent: &parent}
		statuses.documents[moved.document] = moved.key
		statuses.approvals[moved.document] = dispatch.Approval{State: "none", LatestVersion: 3, Slug: "plan-md"}
		statuses.giveAuthoredPlan(moved.document, 1, authoredPlanBlock("a", "implementer"))
		recordtest.Seed(t, h.store.Pool(), record.Issue{Key: moved.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: root, Project: testProject, Title: moved.key, Generation: 1, Status: moved.status}, phase.Admitted)
		plans = append(plans, registration{"a child the daemon moved to " + moved.status, moved.key, moved.document, 1})
	}
	for _, p := range plans {
		t.Run(p.name, func(t *testing.T) {
			refusedSaying(t, registerPlan(h, architect.grant(t), p.issue, p.document, p.version), http.StatusServiceUnavailable, "TASK_IMPORT_PENDING",
				taskImportPendingMessage)
		})
	}
	if len(statuses.requests) != 0 {
		t.Fatalf("register_plan sent %d plans to Dispatch while the import of %s was pending, want none", len(statuses.requests), root)
	}
	completePendingImport(t, h, root, importID)
	for _, p := range plans {
		if recorder := registerPlan(h, architect.grant(t), p.issue, p.document, p.version); recorder.Code != http.StatusOK {
			t.Fatalf("register the plan of %s after its tree's import = %d %s, want 200", p.issue, recorder.Code, recorder.Body)
		}
		requireSelectedVersion(t, statuses, p.issue, p.document, p.version)
	}
}

// TestAnImportedPlanTextEditWaitsForThePendingTaskImport registers a later version of an ordered-step
// plan document that changes only a task's text, while Dispatch holds the owner plan converted from
// it and the issue's task workflow import is pending. Dispatch takes such a version as a text edit of
// the plan it holds, a plan write that leaves no row in the store, so register_plan must refuse it as
// it refuses a task-form plan, send no plan write to Dispatch, and write the edit once the import is done.
func TestAnImportedPlanTextEditWaitsForThePendingTaskImport(t *testing.T) {
	t.Parallel()
	const (
		issue    = typedPlanIssue
		planID   = "8c4b2f0e-3d1a-4e57-9b6c-0f2a1d3e4c5b"
		importID = "b7e1c9a4-2f3d-4c8e-a5b6-7d9e0f1a2b3c"
		oldText  = "Build the parser."
	)
	h, _, d := authoredPlanHarness(t)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	a := taskBlock("a", "implementer")
	a.BlockID, a.Text = "LEGION-208/plan-md#a@1", oldText
	d.givePlan(planDoc, 1, a)
	a.Text = "Build the parser and explain the grammar."
	d.givePlan(planDoc, 2, a)
	d.snapshots[issue] = &dispatch.WorkflowPlan{ID: planID, Generation: 1, Source: "owner", Group: "owner",
		ArtifactID: new(planDoc), Version: new(1), Tasks: []dispatch.WorkflowTask{{ID: "a", BlockID: a.BlockID,
			Role: "implementer", Type: "implementation", Needs: []string{}, Text: oldText}}}
	d.selectPlan = func(request planSelection, held *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error) {
		selected := selectedAuthoredPlan(request)
		selected.Tasks, selected.TextEditBaseVersion = held.Tasks, request.write.PreviousVersion
		return selected, nil
	}
	stagePendingImport(t, h, issue, importID)
	refusedSaying(t, registerPlan(h, grant, issue, planDoc, 2), http.StatusServiceUnavailable, "TASK_IMPORT_PENDING", taskImportPendingMessage)
	if len(d.requests) != 0 {
		t.Fatalf("register_plan sent %d plan writes to Dispatch while the import of %s was pending, want none", len(d.requests), issue)
	}
	completePendingImport(t, h, issue, importID)
	requireRegisteredPlan(t, registerPlan(h, grant, issue, planDoc, 2), 2)
	requireSelectedVersion(t, d, issue, planDoc, 2)
	if len(d.requests) != 1 || d.requests[0].id != planID || d.requests[0].write.PreviousVersion == nil ||
		*d.requests[0].write.PreviousVersion != 1 || len(d.requests[0].write.Tasks) != 0 {
		t.Fatalf("register_plan sent %+v after the import, want one text edit of plan %s from version 1", d.requests, planID)
	}
}

// stagePendingImport stages a task workflow import of issue that has sent nothing yet, as the upgrade
// stages one for each active issue.
func stagePendingImport(t *testing.T, h *harness, issue, importID string) {
	t.Helper()
	staged, err := h.store.Pool().Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		select key, project, $2::uuid, generation, '[]', '{}' from issues where key = $1`, issue, importID)
	if err != nil || staged.RowsAffected() != 1 {
		t.Fatalf("stage the pending import of %s: %s (%v)", issue, staged, err)
	}
}

// completePendingImport saves the import request of issue and completes it, as the daemon does once
// Dispatch has answered.
func completePendingImport(t *testing.T, h *harness, issue, importID string) {
	t.Helper()
	if _, err := h.store.Pool().Exec(t.Context(), `update task_workflow_imports
		set payload = jsonb_build_object('import_id', import_id::text, 'attempts', '[]'::jsonb) where issue = $1`, issue); err != nil {
		t.Fatalf("save the import request of %s: %v", issue, err)
	}
	if err := store.CompleteTaskWorkflowImport(t.Context(), h.store.Pool(), issue, importID, nil, nil); err != nil {
		t.Fatalf("complete the import of %s: %v", issue, err)
	}
}
