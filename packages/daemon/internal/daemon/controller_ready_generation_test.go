package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAReadyWhoseGenerationEndsBeforeItsStartMessageSendsNothing(t *testing.T) {
	t.Parallel()
	k, sup, _, _ := keptController(t, supervise.Claim{State: supervise.StateReady, Session: "ses_controller"})
	m, ok := sup.Machine(claim.ControllerToken("legion"))
	if !ok {
		t.Fatal("no controller machine")
	}
	held := controllerOf(t, sup)
	k.confirm = func(context.Context, supervise.Claim) error {
		if m.Claim().Generation != held.Generation {
			return nil
		}
		if err := m.Handle(context.Background(), supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: *m.Claim().Locator, Kind: runtime.Gone}}); err != nil {
			t.Errorf("relaunch the controller between its ready and its start message: %v", err)
		}
		return nil
	}

	k.ready(held)

	after := m.Claim()
	if after.Generation == held.Generation {
		t.Fatalf("the controller stands at generation %d, the one its ready carried; the test proves nothing", after.Generation)
	}
	if after.Pending != nil {
		t.Fatalf("the ready of generation %d left the pending task %+v on generation %d, want none",
			held.Generation, after.Pending, after.Generation)
	}
}

func TestAReadyWhoseControllerExitsBeforeItsStartMessageQueuesNothing(t *testing.T) {
	t.Parallel()
	k, sup, _, _ := keptController(t, supervise.Claim{State: supervise.StateReady, Session: "ses_controller"})
	held := controllerOf(t, sup)
	m, ok := sup.Machine(held.Token)
	if !ok {
		t.Fatal("no controller machine")
	}
	k.confirm = func(context.Context, supervise.Claim) error {
		return m.Handle(t.Context(), supervise.RequestExit{
			Claim: held.Token, Generation: held.Generation, Session: held.Session, Reason: "the controller exited",
		})
	}

	k.ready(held)

	after := m.Claim()
	if after.Generation != held.Generation || after.Locator != nil {
		t.Fatalf("exit left generation %d and locator %+v, want generation %d with no process",
			after.Generation, after.Locator, held.Generation)
	}
	if after.Pending != nil {
		t.Fatalf("the ended controller retained a start task: %q", after.Pending.Task)
	}
}
