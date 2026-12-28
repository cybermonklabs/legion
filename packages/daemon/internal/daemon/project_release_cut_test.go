package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAProjectReleaseStopEndsAClaimInATurnWithoutWaitingForTheTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn the implementer: %v", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-implement", SessionFile: "/tmp/implement.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-implement"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the implementer's turn: %v", err)
	}
	stops := len(rt.CallsOf("Stop"))

	release := projectReleaser{machines: sup, poll: time.Second}
	refused := release.endClaims(ctx, &releaseRun{bound: time.Now().Add(time.Hour)}, []claim.Token{token},
		supervise.RequestEnd{ProjectRelease: true, Reason: "the project release stops it to delete its pod"}, newRefusals())
	testwait.Eventually(t, "the release's stop to end the implementer in its turn", func() bool {
		return machine.Claim().State == supervise.StateQueued
	})
	if why, ok := refused.of(token); ok {
		t.Fatalf("the release's stop of the implementer in its turn was refused: %s", why)
	}
	if got := machine.Claim(); !got.EndedWork.Turn || got.Session != "ses-implement" || len(rt.CallsOf("Stop")) != stops+1 {
		t.Fatalf("the implementer after the release's stop is %s on %q with ended work %+v and %d new stops, want queued at once with its session kept, its turn cut and one stop",
			got.State, got.Session, got.EndedWork, len(rt.CallsOf("Stop"))-stops)
	}
}
