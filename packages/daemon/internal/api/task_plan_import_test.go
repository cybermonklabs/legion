package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestRegisterPlanWaitsForThePendingTaskImport registers plans while the task workflow import of the
// architect's tree is pending: one for the tree's root and one for a child that the daemon has not
// recorded. A plan in Dispatch leaves no row in the store, and the guard of a rollback past
// 20261228153458_task_workflow_imports counts an issue still in the workflow only once its import
// is done (docs/rollbacks/20261228153458_task_workflow_imports.md). So register_plan must refuse
// while the import is pending, send nothing to Dispatch, and register each plan once it is done.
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
	staged, err := h.store.Pool().Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		select key, project, $2::uuid, generation, '[]', '{}' from issues where key = $1`, root, importID)
	if err != nil || staged.RowsAffected() != 1 {
		t.Fatalf("stage the pending import of %s: %s (%v)", root, staged, err)
	}
	plans := []struct {
		name, issue, document string
		version               int
	}{{"the tree's root", root, planDoc, 4}, {"a child the daemon has not recorded", child, childDoc, 1}}
	for _, p := range plans {
		t.Run(p.name, func(t *testing.T) {
			refusedSaying(t, registerPlan(h, architect.grant(t), p.issue, p.document, p.version), http.StatusServiceUnavailable, "TASK_IMPORT_PENDING",
				"the daemon has not finished importing the task workflow of LEGION-208 into Dispatch, so register_plan recorded nothing; call register_plan again in a few minutes")
		})
	}
	if len(statuses.requests) != 0 {
		t.Fatalf("register_plan sent %d plans to Dispatch while the import of %s was pending, want none", len(statuses.requests), root)
	}
	if _, err := h.store.Pool().Exec(t.Context(), `update task_workflow_imports
		set payload = jsonb_build_object('import_id', import_id::text, 'attempts', '[]'::jsonb) where issue = $1`, root); err != nil {
		t.Fatalf("save the import request of %s: %v", root, err)
	}
	if err := store.CompleteTaskWorkflowImport(t.Context(), h.store.Pool(), root, importID, nil, nil); err != nil {
		t.Fatalf("complete the import of %s: %v", root, err)
	}
	for _, p := range plans {
		if recorder := registerPlan(h, architect.grant(t), p.issue, p.document, p.version); recorder.Code != http.StatusOK {
			t.Fatalf("register the plan of %s after its tree's import = %d %s, want 200", p.issue, recorder.Code, recorder.Body)
		}
		requireSelectedVersion(t, statuses, p.issue, p.document, p.version)
	}
}
