package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestArchitectResumesAStandingLegacyBootstrapAfterItsExactTaskEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim = st.HasTaskClaim
	const bootstrap = "bootstrap"
	const repository = "acme/widgets"
	r.sup.deps.StepStands = func(_ context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		return c.Issue == custodyTestIssue && d.Phase == phase.Admitted && d.Generation == 1 && d.PlanTask == bootstrap, nil
	}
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
	r.rt.ScriptPodRepository(owner, repository)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(owner, machine)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	if got := machine.Claim().WorkingRepository; got == nil || got.StringOrEmpty() != repository {
		t.Fatalf("the running architect's recorded repository = %v, want %q", got, repository)
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Repository: new(repository), Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: repository}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || launch.Claim != owner || launch.Session == "" || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		t.Fatalf("the original architect's exact task was not delivered: %+v, found %t, %v", launch, found, err)
	}
	snapshot.Attempts[0].Report = &report.Receipt{ID: "the-architects-implementation-receipt", Issue: custodyTestIssue,
		Run: launch.Attempt, Launch: launch.Launch, Session: launch.Session, Status: report.Accepted}
	if err := w.settleTaskDeliveries(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if p := machine.View().Claim.Pending; p != nil {
		t.Fatalf("the exact task's delivery remained queued after its receipt: %+v", p)
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := machine.StopTaskProcess(ctx, launch.ProcessGeneration); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskProcessExit(ctx, launch); err != nil {
		t.Fatal(err)
	}

	start := supervise.StartWork{Phase: phase.Admitted, Generation: 2, PlanTask: bootstrap}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner, Start: start}); !errors.Is(err, supervise.ErrStartLeft) {
		t.Fatalf("start a superseded phase = %v, want refusal before launch", err)
	}
	if c := machine.View().Claim; c.Generation != launch.ProcessGeneration || c.State != supervise.StateQueued ||
		c.ProcessEndedAt().IsZero() || c.ProcessEnded.Incarnation != launch.ProcessLocator.Incarnation {
		t.Fatalf("a superseded bootstrap did not leave the exact architect process ended and queued: %+v", c)
	}
	start.Generation = 1
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner, Start: start}); err != nil {
		t.Fatalf("start the standing legacy bootstrap: %v", err)
	}
	if c := machine.View().Claim; c.Generation == launch.ProcessGeneration || c.Locator == nil || c.State != supervise.StateLaunching {
		t.Fatalf("the standing legacy bootstrap left the architect at generation %d, state %s, locator %+v", c.Generation, c.State, c.Locator)
	}
}
