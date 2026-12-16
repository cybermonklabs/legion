package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	planwords "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
)

// A task that names no steps runs the project's default steps, so register_plan judges it by them.
// Task a of this plan names none and needs no task, and task b needs a. Where the default steps
// are `acceptance:owner` alone, a has no implementer and so no pull request, and b has no work of
// a to join: register_plan refuses the plan (PLAN_REFUSED). Where they hold the implementer, a
// opens its own pull request and the plan is taken.
//
// The fault it catches is the refusal of a needed task with no pull request judged on the steps
// the block names alone, which takes the first plan (its control: register_plan judging the plan
// with no default steps, under which the row "acceptance only" answers 200).
func TestRegisterPlanRefusesNeededTaskWithCodeFreeDefaultSteps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []planwords.Step
		want  int
	}{
		{"acceptance only", []planwords.Step{{Role: "acceptance", Key: "owner"}}, http.StatusConflict},
		{"implementation and review", []planwords.Step{{Role: "implementer"}, {Role: "reviewer"}}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proof := newLiveProofOn(t, workflowNATS(t))
			r := newTasksPodRig(t, &proof, false)
			r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
				config.Project{DefaultSteps: tc.steps}, nil)
			r.boot()
			r.registerArchitects()
			text := fmt.Sprintf(":::plan_task{#a}\nDo a.\n:::\n\n:::plan_task{#b needs=\"dispatch://%s/artifact/plan-md#b-a\" steps=\"implementer reviewer\"}\nDo b.\n:::\n", r.key)
			artifact := r.document("plan.md", text)
			status, body := r.registerPlan(artifact, 1)
			if status != tc.want {
				t.Fatalf("register with default steps %v = %d %s, want %d", tc.steps, status, body, tc.want)
			}
			if tc.want == http.StatusConflict && !strings.Contains(body, "PLAN_REFUSED") {
				t.Fatalf("refusal = %s, want PLAN_REFUSED", body)
			}
		})
	}
}
