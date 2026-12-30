package taskway

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAnOrderGoesToTheLauncherOfThePresentRun(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{turn: "turn-1", reason: "nothing to compact"}
	orders := Orders{Runs: fakeRuns{agentToken: agentRun}, Launcher: launcher}
	if turn := orders.OpenTurn(agentToken); turn != "turn-1" {
		t.Fatalf("OpenTurn = %q, want the turn of the launcher's state", turn)
	}
	if cancelled, err := orders.CancelTurn(t.Context(), agentToken, "turn-1"); err != nil || !cancelled {
		t.Fatalf("CancelTurn = %t, %v; want the launcher's yes", cancelled, err)
	}
	if compacted, reason, err := orders.Compact(t.Context(), agentToken, "keep the task"); err != nil || compacted || reason != "nothing to compact" {
		t.Fatalf("Compact = %t, %q, %v; want the launcher's no with its reason", compacted, reason, err)
	}
	if want := []string{"cancel turn-1", "compact keep the task"}; !slices.Equal(launcher.orders, want) {
		t.Fatalf("the launcher got %q, want %q", launcher.orders, want)
	}
	if want := []Run{agentRun, agentRun}; !slices.Equal(launcher.asked, want) {
		t.Fatalf("the orders went to the runs %+v, want %+v", launcher.asked, want)
	}
}

func TestAnAgentWithoutARunGetsNoOrder(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{turn: "turn-1"}
	orders := Orders{Runs: fakeRuns{agentToken: agentRun}, Launcher: launcher}
	if turn := orders.OpenTurn(shimToken); turn != "" {
		t.Errorf("OpenTurn = %q for an agent without a run, want none", turn)
	}
	if _, err := orders.CancelTurn(t.Context(), shimToken, "turn-1"); !errors.Is(err, runtime.ErrAgentNotOpen) {
		t.Errorf("CancelTurn = %v, want ErrAgentNotOpen", err)
	}
	if _, _, err := orders.Compact(t.Context(), shimToken, ""); !errors.Is(err, runtime.ErrAgentNotOpen) {
		t.Errorf("Compact = %v, want ErrAgentNotOpen", err)
	}
	if len(launcher.orders) != 0 {
		t.Errorf("the launcher got %q, want nothing", launcher.orders)
	}
}
