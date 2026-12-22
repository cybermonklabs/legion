package workflow

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func TestSelectionCannotRemoveAReferencedTask(t *testing.T) {
	for _, tc := range []struct {
		name   string
		needed bool
	}{
		{"no needer", false},
		{"unfinished needer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			parent := stepRootOf(t, pool, "ACME-1", phase.Admitted)
			child := stepChildRecord("ACME-2", phase.Admitted, nil)
			child.Tree, child.Parent = parent.Key, &parent.Key
			seedIssue(t, pool, child)
			apply := applyFacts(t, pool, engine)
			give := func(issue string, generation uint64, version int, tasks ...plan.Task) {
				fact := laterVersion(t, issue, generation, version, tasks...)
				fact.GivenBy = claim.Token(treeRoleToken(t, parent.Key, claim.RoleArchitect))
				mustTake(t, "initial plan of "+issue, apply(planID(issue, generation, version), fact))
			}
			task := func(issue, id string, needs ...string) plan.Task {
				block := keyed(t, id, "", []string{"implementer", "reviewer"}, needs...)
				block.BlockID = issue + "/plan-md#" + id + "@1"
				return block
			}
			build := task(child.Key, "build")
			finish := task(child.Key, "finish", "build")
			give(child.Key, child.Generation, 1, build, finish)
			if tc.needed {
				deliver := task(parent.Key, "deliver")
				deliver.Qualified = []plan.QualifiedNeed{{
					Word: "dispatch://ACME-2/artifact/plan-md#b-build", Issue: child.Key,
					Document: "dispatch://ACME-2/artifact/plan-md", Task: "build",
				}}
				give(parent.Key, parent.Generation, 1, deliver)
			}

			finish.Needs = nil
			removal := laterVersion(t, child.Key, child.Generation, 2, finish)
			removal.GivenBy = claim.Token(treeRoleToken(t, parent.Key, claim.RoleArchitect))
			result := apply(planID(child.Key, child.Generation, 2), removal)
			wantVersion, wantBuild := 2, false
			if tc.needed {
				refusal := result.Refusal
				if refusal == nil || refusal.Status != http.StatusConflict || refusal.Code != "PLAN_REFUSED" ||
					!slices.ContainsFunc(refusal.Reasons, func(reason plan.Refusal) bool {
						return reason.Task == "build" && strings.Contains(reason.Reason, "task deliver of ACME-1")
					}) {
					t.Errorf("removing ACME-2's build = %+v (refusal %+v), want PLAN_REFUSED naming task deliver of ACME-1", result, refusal)
				}
				wantVersion, wantBuild = 1, true
			} else {
				mustTake(t, "the same removal without a needer", result)
			}
			selected := planStandingOf(t, pool, engine, child.Key, child.Generation).plan
			if selected == nil {
				t.Fatal("ACME-2 has no selected plan after the attempted removal")
			}
			if _, hasBuild := selected.TaskOf("build"); selected.Version.Version != wantVersion || hasBuild != wantBuild {
				t.Fatalf("ACME-2 selected version %d (holds build: %t), want version %d (holds build: %t)",
					selected.Version.Version, hasBuild, wantVersion, wantBuild)
			}
		})
	}
}
