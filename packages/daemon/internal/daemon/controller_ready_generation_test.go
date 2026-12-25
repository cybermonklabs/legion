package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
