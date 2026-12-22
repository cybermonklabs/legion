package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const stepOrderModel = "step-order-model"
const stepOrderCoder = `:::plan_role{#coder type="implementation" model="` + stepOrderModel + `"}
Change the repository.
:::

`

func TestAnUnnamedFailureReturnsByTheReportingStepsType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		role, definition string
		from             phase.Phase
		to               int
	}{
		{role: "tester", from: phase.Testing, to: 2},
		{role: "auditor", from: phase.Step, to: 1, definition: `:::plan_role{#auditor type="design" model="` + stepOrderModel + `"}
Audit the design.
:::

`},
	} {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false, stepOrderModel)
			registerOrderedPlan(r, stepOrderCoder+tc.definition+planOf("implementer", "coder", tc.role, "acceptance:owner"))
			r.openGate(phase.Implementing)
			first, step := expectOrderedStep(r, "a", 1, phase.Implementing)
			r.implement(first, step)
			coder, _ := expectOrderedStep(r, "a", 2, phase.Step)
			finishOrderedImplementation(r, coder, r.lasts["a"])
			reporter, _ := expectOrderedStep(r, "a", 3, tc.from)
			req := api.HandoffCompleteRequest{Summary: "work failed", Verdict: "fail", Commit: r.lasts["a"]}
			if tc.from == phase.Testing {
				req.Report = r.report(reporter.session, "test")
			}
			if status, body := r.complete(reporter, req); status != http.StatusOK {
				t.Fatalf("the failure from %s = %d %s, want 200", tc.role, status, body)
			}
			reporter.endTurn()
			want, next := first, phase.Implementing
			if tc.to == 2 {
				want, next = coder, phase.Step
			}
			worker, _ := expectOrderedStep(r, "a", tc.to, next)
			if worker.token != want.token || worker.session != want.session {
				t.Fatalf("%s returned to %s in %s, want %s in %s", tc.role, worker.token, worker.session, want.token, want.session)
			}
		})
	}
}

func TestLastImplementationRoleOwnsTheRetro(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		legacy, coderImplements bool
	}{
		{name: "a coder does the retro beside the merge", coderImplements: true},
		{name: "a coder completes the legacy retro without a verdict", legacy: true, coderImplements: true},
		{name: "the implementer keeps the retro of a plan main accepts", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false, stepOrderModel)
			definition := stepOrderCoder
			if !tc.coderImplements {
				definition = strings.Replace(definition, `type="implementation"`, `type="design"`, 1)
			}
			registerOrderedPlan(r, definition+planOf("implementer", "coder", "tester", "acceptance:owner"))
			r.openGate(phase.Implementing)
			if tc.legacy {
				r.walkTodaysLine()
			}
			first, step := expectOrderedStep(r, "a", 1, phase.Implementing)
			r.implement(first, step)
			coder, _ := expectOrderedStep(r, "a", 2, phase.Step)
			finishOrderedImplementation(r, coder, r.lasts["a"])
			tester, step := expectOrderedStep(r, "a", 3, phase.Testing)
			r.test(tester, step)
			r.waitPhase(phase.Accepting)
			r.signOff(r.key)
			worker, role := coder, "coder"
			if !tc.coderImplements {
				worker, role = first, "implementer"
			}
			finishOrderedRetro(r, worker)
			checkOrderedRetro(r, worker, role)
		})
	}
}

func registerOrderedPlan(r *tasksRig, text string) {
	r.t.Helper()
	if status, body := r.registerPlan(r.document("plan.md", text), 1); status != http.StatusOK {
		r.t.Fatalf("register_plan = %d %s, want 200", status, body)
	}
}
