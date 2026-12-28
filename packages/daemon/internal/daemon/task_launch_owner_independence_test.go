package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTaskReviewReplacesTheArchitectWhoAuthoredItsInputUnderTheOwnerKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	const priorAttempt = "f6a67ac8-befc-4bbc-b873-b82c626097bb"
	const authorSession = "ses-architect-before-restart"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	owner, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	architect := supervise.Claim{Token: owner, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
		TreeEpoch: lifetime.Epoch, Role: claim.RoleArchitect, State: supervise.StateQueued}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, architect)
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(owner, machine)
	if ownerSession := machine.View().Claim.Session; ownerSession == "" || ownerSession == authorSession {
		t.Fatalf("the existing architect should be ready in a new session, got %q", ownerSession)
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan: &dispatch.WorkflowPlan{ID: "selected", Group: "owner"},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: priorAttempt, TaskKey: "build", TeamRun: take.TeamRun, PlanID: "selected", Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"},
				Launches:   []dispatch.WorkflowLaunch{{Number: 1, Agent: "owner", Session: authorSession}},
				Report: &report.Receipt{ID: "implementation-report", Issue: custodyTestIssue, Run: priorAttempt, Launch: 1,
					Session: authorSession, Status: report.Accepted, Facts: report.Facts{Commit: head}}},
			{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun, PlanID: "selected", Current: true,
				Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Agent: "architect"},
				Inputs:     []dispatch.WorkflowInput{{Attempt: priorAttempt, Attests: true}}},
		}}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	review, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "review", custodyTestAttempt)
	if err != nil || !found || review.Claim == owner || review.ProcessGeneration == 0 {
		t.Fatalf("review of the owner's work = %+v, found %t, err %v, want an independent process instead of the author’s architect claim %s",
			review, found, err, owner)
	}
	if pending := machine.View().Claim.Pending; pending != nil && pending.TaskLaunch != nil {
		t.Fatalf("the architect received an attestation task for the work it authored: %+v", pending.TaskLaunch)
	}
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 2 || calls[1].Spec.Claim != review.Claim || calls[1].Spec.Role != claim.RoleReviewer {
		t.Fatalf("runtime spawned %+v, want the architect and its independent reviewer %s", calls, review.Claim)
	}
}

func TestOwnerTaskUsesArchitectIdentityAndKeepsItsAlreadyConfirmedBinding(t *testing.T) {
	t.Parallel()
	snapshot := dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{Group: "owner-alone"}}
	attempt := dispatch.WorkflowAttempt{TaskKey: "build",
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"},
		Launches:   []dispatch.WorkflowLaunch{{Number: 1, Agent: "owner", Placement: &report.Placement{Workspace: "issue"}}}}
	slot := dispatch.WorkflowTaskSlot{ReadinessRevision: 7}
	agent := taskAgentKey(snapshot, attempt)
	for _, tc := range []struct {
		number uint64
		want   string
	}{{1, "owner"}, {2, "architect"}} {
		saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Launch: tc.number}}
		if got := taskLaunchBinding(snapshot, attempt, slot, saved, agent).AgentKey; got != tc.want {
			t.Errorf("launch %d sends agent key %q, want %q", tc.number, got, tc.want)
		}
	}
}
