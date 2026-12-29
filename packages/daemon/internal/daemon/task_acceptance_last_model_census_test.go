package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskAcceptanceFailureRecordsTheModelThatAnsweredLast(t *testing.T) {
	t.Parallel()
	r, client := newKeyedSessionPlanRig(t, 1, nil, nil)
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	selectKeyedSessionPlan(t, r, client, `:::plan_task{#build role="implementer" merges="false"}
Prepare the widget fixture.
:::

:::plan_task{#accept role="acceptance" agent="owner" attests="dispatch://`+r.key+`/artifact/plan-md#b-build"}
Judge the widget fixture against the request.
:::
`)
	approveTypedPlan(r)
	implementation := takeKeyedSessionTask(r, client, "build", claim.RoleImplementer)
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"widget.txt": "unaccepted widget\n"}, "prepare the widget")
	implementation.submit(t, client, report.Facts{Summary: "Prepared the widget.", Commit: head, Body: "{}"})
	implementation.worker.endTurn()
	acceptance := takeKeyedSessionTask(r, client, "accept", claim.RoleArchitect)
	if acceptance.saved.Claim != architect.token || acceptance.saved.Session != architect.session {
		t.Fatalf("acceptance ran in %s on %s, want the assigned architect's session %s on %s", acceptance.saved.Session,
			acceptance.saved.Claim, architect.session, architect.token)
	}
	const first, last = "stand-in/architect-first", "stand-in/architect-last"
	architect.model = first
	architect.answer()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record the first answering model on acceptance", func() bool {
		step := keyedSessionStep(t, r, acceptance.start.Run)
		return step != nil && step.Model == first && step.Session == architect.session
	})
	prior := r.d.claim(architect.token)
	if prior.Session != acceptance.saved.Session || prior.Generation != acceptance.saved.ProcessGeneration || !prior.InTurn {
		t.Fatalf("the first answer did not come from the active acceptance session: %+v", prior)
	}
	architect.model = last
	architect.answer()
	architect.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to process the stream through acceptance's turn end", func() bool {
		observed := r.d.claim(architect.token)
		return observed.Session == prior.Session && observed.Generation == prior.Generation && observed.LastTurnEnd != nil &&
			(prior.LastTurnEnd == nil || observed.LastTurnEnd.After(*prior.LastTurnEnd))
	})
	result := acceptance.submit(t, client, report.Facts{Summary: "The widget omitted a required case.", Verdict: "fail",
		Commit: head, FailedTasks: []string{"build"}})
	view := readTypedPlan(t, client, r.key)
	returned := typedPlanSlot(t, view, "build").Attempt
	if returned == "" || returned == implementation.start.Run || attestationAttempt(t, view, returned).Previous != implementation.start.Run {
		t.Fatalf("acceptance report %s did not return the named build from its original attempt %s: %+v", result.ID, implementation.start.Run, view.Tasks)
	}
	step := keyedSessionStep(t, r, acceptance.start.Run)
	if step == nil || step.Role != "acceptance" || step.Result != "failed" || step.Session != architect.session || step.EndedAt == nil {
		t.Fatalf("failed acceptance did not retain its own role, verdict and architect session: %+v", step)
	}
	if step.Model != last {
		t.Fatalf("failed acceptance published model %q, want the last answering model %q", step.Model, last)
	}
}
