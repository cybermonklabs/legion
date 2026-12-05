package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestASweepEndedTurnReleasesTheIssuesHeldTake(t *testing.T) {
	t.Parallel()
	rig, values := newTakeIssueRig(t)
	tester, waiting := rig.ready(claim.RoleTester, fake.NewConn())
	implementer, err := claim.NewToken(rig.project, "LEGION-209", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	locator, err := rig.rt.Spawn(rig.ctx, runtime.SpawnSpec{Claim: implementer, Role: claim.RoleImplementer})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	conn.SetStreaming(true)
	rig.conns.Register(implementer, conn)
	if _, err := rig.sup.restore(rig.ctx, []supervise.Claim{{Token: implementer, Project: rig.project, Tree: "LEGION-208",
		Issue: "LEGION-209", Role: claim.RoleImplementer, Generation: 1, State: supervise.StateWorking, Locator: &locator,
		Session: "ses-implementer", SessionFile: "/sessions/implementer.jsonl", PluginContract: rig.sup.deps.PluginContract}}); err != nil {
		t.Fatal(err)
	}
	writing, ok := rig.sup.Machine(implementer)
	if !ok {
		t.Fatal("the restored implementer has no machine")
	}
	handleTaskEvent(t, waiting, supervise.RequestDeliver{Claim: tester, Task: "test the branch", ID: "outbox:2", Phase: phase.Testing, Generation: 1})
	adoptions := rig.adoptions()
	if a := takeValue(t, waiting, values); a.Outcome != supervise.TakeOutcomeRefused || a.Hold != supervise.HoldIssueInTurn {
		t.Fatalf("tester during the restored turn = %+v, want refused issue-in-turn", a)
	}
	old := takeRequest(t, waiting, values)
	conn.SetStreaming(false)
	rig.sup.post(implementer, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: locator, Kind: runtime.Alive, At: time.Now()}})
	waitForNewTaskRevision(t, values, old)
	if writing.View().State != supervise.StateIdle {
		t.Fatalf("implementer is %s after the sweep found its turn over, want idle", writing.View().State)
	}
	if a := takeValue(t, waiting, values); a.Outcome != supervise.TakeOutcomeAccepted || a.Text != "test the branch" || rig.adoptions() != adoptions+1 {
		t.Fatalf("tester after the sweep = %+v, adoptions = %d; want accepted and %d adoptions", a, rig.adoptions(), adoptions+1)
	}
}
