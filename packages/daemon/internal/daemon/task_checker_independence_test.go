package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// TestAReviewOfWorkBuiltOnCheckedWorkGoesToAnAgentThatWroteNoneOfIt plans the final review of C for
// alpha, the agent that wrote A. C needs the review of A, not A itself, so the work C holds reaches A
// only through that checker. The daemon gives the final review of C to an independent agent.
func TestAReviewOfWorkBuiltOnCheckedWorkGoesToAnAgentThatWroteNoneOfIt(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	link := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" agent="alpha" merges="false"}
Implement part A.
:::

:::plan_task{#review-a role="reviewer" needs=%[1]q attests=%[1]q}
Review part A.
:::

:::plan_task{#c role="implementer" needs=%[2]q merges="false"}
Build part C on the reviewed part A.
:::

:::plan_task{#review-c role="reviewer" agent="alpha" needs=%[3]q attests=%[3]q}
Review part C.
:::
`, link+"a", link+"review-a", link+"c"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	a := takeFormerAgentTask(r, client, "a", "")
	headA := r.repo.Commit(t, "work-a", map[string]string{"a.txt": "part A\n"}, "Implement part A")
	a.submit(t, client, report.Facts{Summary: "Implemented part A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	reviewA := takeFormerAgentTask(r, client, "review-a", "")
	reviewA.submit(t, client, report.Facts{Summary: "Part A passes review.", Commit: headA, Verdict: "pass", Body: "{}"})
	reviewA.worker.endTurn()

	c := takeFormerAgentTask(r, client, "c", "")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/work-c", headA)
	headC := r.repo.Commit(t, "work-c", map[string]string{"c.txt": "part C\n"}, "Build part C on part A")
	c.submit(t, client, report.Facts{Summary: "Built part C.", Commit: headC, Body: "{}"})
	c.worker.endTurn()

	reviewC := takeFormerAgentTask(r, client, "review-c", "")
	if reviewC.worker.token == a.worker.token || strings.Contains(string(reviewC.worker.token), "alpha") ||
		reviewC.worker.session == a.worker.session {
		t.Fatalf("the final review of C, which holds A's work, runs as %s in session %s; A was written as %s in session %s",
			reviewC.worker.token, reviewC.worker.session, a.worker.token, a.worker.session)
	}
}
