package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // The fixture enables the staged workspace attribute for the document writer.
func TestADocumentBackedTaskPlanUsesItsStoredDefectAndWorkspace(t *testing.T) {
	rig := newCloseRig(t, "VCLQ")
	rig.protectedMerge(t, 70)
	receipt := rig.seedDefect(t)
	t.Cleanup(pmdoc.CreateStagedForTest())
	document := createIssueDocument(t, rig.handler, rig.issue, "plan.md", fmt.Sprintf(`:::plan_task{#repair role="implementer" workspace="worktree" fixes_defect="%s"}
Repair the recorded defect in the delivered work.
:::

:::plan_task{#unrelated role="implementer"}
Check inventory labels independently of the repair.
:::
`, receipt))
	planID := uuid.NewString()
	selectPlan := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/v2/issues/" + rig.issue + "/plans/" + planID}}
	body := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
		"tasks": []any{closeTask("repair", map[string]any{"needs": []string{}}),
			closeTask("unrelated", map[string]any{"needs": []string{}, "fixes_defect": receipt})},
	}
	wantStatus(t, "select a stored plan with an authored defect", rig.serve(rig.request(t, selectPlan, tourRequest{As: rig.daemon, Body: body}, "")), http.StatusOK)

	readWorkflow := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.issue + "/workflow"}}
	selected := decodeBody[struct {
		Plan *model.PlanRecord `json:"plan"`
	}](t, wantStatus(t, "read the selected authored plan", rig.serve(rig.request(t, readWorkflow, tourRequest{As: tourPerson("alice")}, "")), http.StatusOK)).Plan
	if selected == nil || selected.ID != planID || selected.ArtifactID == nil || *selected.ArtifactID != document.ID ||
		selected.Version == nil || *selected.Version != 1 || len(selected.Tasks) != 2 {
		t.Fatalf("selected plan = %+v, want plan %s with the two blocks of document %s version 1", selected, planID, document.ID)
	}
	repair, unrelated := selected.Tasks[0], selected.Tasks[1]
	if repair.ID != "repair" || repair.Workspace == nil || *repair.Workspace != "worktree" {
		t.Fatalf("the selected repair did not carry its authored worktree: %+v", repair)
	}
	if repair.FixesDefect != receipt {
		t.Errorf("selected repair fixes_defect = %q, want the stored defect receipt %s", repair.FixesDefect, receipt)
	}
	if unrelated.ID != "unrelated" || unrelated.FixesDefect != "" {
		t.Errorf("selected task %s fixes_defect = %q, want the unrelated block's absent defect", unrelated.ID, unrelated.FixesDefect)
	}
	if !t.Failed() {
		t.Logf("the selected repair carries authored defect %s and workspace worktree; the unrelated task claimed no defect", receipt)
	}
}
