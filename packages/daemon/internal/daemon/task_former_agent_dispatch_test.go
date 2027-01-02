package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The review fails while the task's agent is still in the turn that sent its report, and the plan
// now names another agent for the task.
func TestReturnedWorkGoesToAnotherAgentOnlyAfterTheFormerOneHasEnded(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	plan := func(worker string) string {
		return fmt.Sprintf(`:::plan_task{#a role="implementer" agent=%[1]q merges="false"}
Implement the change.
:::

:::plan_task{#review role="reviewer" agent="gamma" needs=%[2]q attests=%[2]q}
Review the change.
:::
`, worker, "dispatch://"+r.key+"/artifact/plan-md#b-a")
	}
	artifact := r.document("plan.md", plan("alpha"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	former := takeFormerAgentTask(r, client, "a", "")
	updateTypedPlan(r, artifact, 2, plan("beta"), http.StatusOK)
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"a.txt": "first\n"}, "Implement a")
	former.submit(t, client, report.Facts{Summary: "Implemented a.", Commit: head, Body: "{}"})
	review := takeFormerAgentTask(r, client, "review", "")
	review.submit(t, client, report.Facts{Summary: "a needs a change.", Commit: head, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"})
	review.worker.endTurn()

	next := takeFormerAgentTask(r, client, "a", former.start.Run)
	if next.worker.token == former.worker.token {
		t.Fatalf("the returned task went to its former agent %s, and the plan names beta", former.worker.token)
	}
	calls := r.rt.Calls()
	stop := slices.IndexFunc(calls, func(c fake.Call) bool { return c.Method == "Stop" && c.Locator.Claim == former.worker.token })
	start := slices.IndexFunc(calls, func(c fake.Call) bool { return c.Method == "Spawn" && c.Spec.Claim == next.worker.token })
	seen, err := r.rt.Probe(t.Context(), *former.saved.ProcessLocator)
	if err != nil || stop < 0 || start < 0 || stop > start || seen.Kind != runtime.Gone {
		t.Fatalf("the former agent's stop is call %d, the next agent's start is call %d and the former process is %v (%v); want the stop first and the process gone",
			stop, start, seen.Kind, err)
	}
}

func takeFormerAgentTask(r *tasksRig, client *dispatch.HTTPClient, task, before string) attestationTask {
	r.t.Helper()
	return takeNativeTask(r, client, "the next attempt of the task "+task, nil, func(attempt dispatch.WorkflowAttempt) bool {
		return attempt.Definition.ID == task && attempt.ID != before
	})
}
