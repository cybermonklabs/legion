package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

	var runsAs claim.Token
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the launch of the final review of C", func() bool {
		slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "review-c")
		if slot.Attempt == "" {
			return false
		}
		saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, slot.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		runsAs = saved.Claim
		return found && runsAs != ""
	})
	if runsAs == a.worker.token || strings.Contains(string(runsAs), "alpha") {
		t.Fatalf("the final review of C, which holds A's work, is launched as %s; A was written as %s", runsAs, a.worker.token)
	}
}

// TestAFinalCheckOfTwoInputsGoesToAnAgentThatWroteNeitherInEitherOrder plans the final check of C and
// A for alpha, the agent that wrote A. A merges apart, and C needs only A's review, so the walk from C
// reaches A through its review and stops at A's merge. The check attests A itself too, so alpha
// wrote work it checks in both orders of its inputs. An alpha of another team wrote nothing here.
func TestAFinalCheckOfTwoInputsGoesToAnAgentThatWroteNeitherInEitherOrder(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-41"
	reported := func(id, key, agent, teamIssue string, definition dispatch.WorkflowTask, inputs ...dispatch.WorkflowInput) dispatch.WorkflowAttempt {
		session := "session-" + id
		return dispatch.WorkflowAttempt{ID: id, TaskKey: key, TeamProject: "LEGION", TeamIssue: teamIssue, Definition: definition, Inputs: inputs,
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: session, Agent: agent}},
			Report:   &report.Receipt{Launch: 1, Session: session}}
	}
	for _, tc := range []struct {
		name      string
		teamOfA   string
		cFirst    bool
		wroteWork bool
	}{
		{name: "C is walked first", cFirst: true, wroteWork: true},
		{name: "A is walked first", wroteWork: true},
		{name: "A was written by an alpha of another team", teamOfA: "LEGION-42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := reported("attempt-a", "a", "alpha", tc.teamOfA, dispatch.WorkflowTask{ID: "a", Role: "implementer", Agent: "alpha", Merges: new(true)})
			reviewA := reported("attempt-review-a", "review-a", "beta", "", dispatch.WorkflowTask{ID: "review-a", Role: "reviewer", Attests: []string{"a"}},
				dispatch.WorkflowInput{Attempt: a.ID, Attests: true})
			c := reported("attempt-c", "c", "gamma", "", dispatch.WorkflowTask{ID: "c", Role: "implementer", Agent: "gamma", Merges: new(false)},
				dispatch.WorkflowInput{Attempt: reviewA.ID})
			inputs := []dispatch.WorkflowInput{{Attempt: a.ID, Attests: true}, {Attempt: c.ID, Attests: true}}
			if tc.cFirst {
				slices.Reverse(inputs)
			}
			check := dispatch.WorkflowAttempt{ID: "attempt-review", TaskKey: "review", TeamProject: "LEGION", Inputs: inputs,
				Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Agent: "alpha", Attests: []string{"a", "c"}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{a, reviewA, c, check}}
			if got := taskAgentWroteCheckedWork(snapshot, check, "alpha"); got != tc.wroteWork {
				t.Fatalf("alpha wrote work the final check attests = %t with inputs %+v, want %t", got, inputs, tc.wroteWork)
			}
		})
	}
}
