package daemon

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A tester task that needs no task and names no pull request starts on its own: the daemon starts the
// tester at the repository's revision, and neither Dispatch nor the runtime holds an implementer for it.
func TestAStandaloneTesterStartsWithoutAnImplementer(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	base := r.repo.Head(t, "main")
	artifact := r.document("plan.md", `:::plan_task{#test role="tester" workspace="worktree"}
Check the main revision on its own.
:::
`)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the standalone tester's plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	launched := awaitStandaloneLaunch(r, client, "test")
	requireNoImplementer(r, launched)
	tester := takeAttestationTask(r, client, "test", claim.RoleTester, base, 0)
	view := readTypedPlan(t, client, r.key)
	requireNoImplementer(r, view)
	attempt := attestationAttempt(t, view, tester.start.Run)
	if view.Plan == nil || len(view.Plan.Tasks) != 1 || len(attempt.Inputs) != 0 || len(view.PullRequests) != 0 ||
		tester.placement.PullID != 0 || tester.placement.Revision != base {
		t.Fatalf("the standalone tester acquired an input or a pull request: plan %+v, attempt %+v, placement %+v, pulls %+v",
			view.Plan, attempt, tester.placement, view.PullRequests)
	}
}

func awaitStandaloneLaunch(r *tasksRig, client *dispatch.HTTPClient, task string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	return testwait.Until(r.t, "the confirmed launch of "+task, func() (dispatch.WorkflowSnapshot, bool) {
		r.attach()
		view := readTypedPlan(r.t, client, r.key)
		attempt, found := taskAttemptOf(view, typedPlanSlot(r.t, view, task).Attempt)
		return view, found && slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
			return !l.Retired && l.Session != "" && l.Placement != nil
		})
	})
}

func requireNoImplementer(r *tasksRig, view dispatch.WorkflowSnapshot) {
	r.t.Helper()
	for _, attempt := range view.Attempts {
		if attempt.Definition.Role == string(claim.RoleImplementer) || attempt.Definition.Role == "joiner" {
			r.t.Fatalf("Dispatch holds an implementation attempt beside the standalone tester: %+v", attempt)
		}
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleImplementer {
			r.t.Fatalf("the daemon started an implementer for the standalone tester: %s %s", call.Method, call.Spec.Claim)
		}
	}
}
