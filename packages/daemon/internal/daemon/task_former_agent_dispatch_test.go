package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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

// takeFormerAgentTask waits for the prompt of a task's next attempt after before, and starts its turn.
func takeFormerAgentTask(r *tasksRig, client *dispatch.HTTPClient, task, before string) attestationTask {
	t := r.t
	t.Helper()
	var got attestationTask
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the prompt of task "+task, func() bool {
		r.attach()
		for _, c := range r.claims {
			if c.issue != r.key || c.role == claim.RoleArchitect {
				continue
			}
			select {
			case p := <-c.prompts:
				_, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				var start reportTaskIdentity
				if !ok || json.Unmarshal([]byte(body), &start) != nil {
					t.Fatalf("%s got a prompt with no task: %+v", c.token, p)
				}
				if start.Run == before || attestationAttempt(t, readTypedPlan(t, client, r.key), start.Run).Definition.ID != task {
					c.prompts <- p
					continue
				}
				if turn, begun := c.begunAt(p); begun {
					c.awaitTurn(p, turn)
				} else {
					c.startTurn(p)
				}
				got = attestationTask{worker: c, start: start, message: p.Message}
				return true
			default:
			}
		}
		return false
	})
	view := readTypedPlan(t, client, r.key)
	saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, typedPlanSlot(t, view, task).Key, got.start.Run)
	if err != nil || !found || saved.Claim != got.worker.token || saved.ProcessLocator == nil {
		t.Fatalf("the prompt of task %s has no saved process: %+v (found %t, %v)", task, saved, found, err)
	}
	got.saved = saved
	got.placement = *attestationAttempt(t, view, got.start.Run).Launches[0].Placement
	return got
}
