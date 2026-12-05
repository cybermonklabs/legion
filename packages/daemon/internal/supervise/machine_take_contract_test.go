package supervise

import (
	"strings"
	"testing"
)

func TestNewMachineTakesAZeroTaskTakeContractAndRefusesANegativeOne(t *testing.T) {
	h := newBareHarness(t)
	deps := h.deps
	deps.TaskTakeContract = 0
	if _, err := NewMachine(h.ctx, deps, queuedClaim()); err != nil {
		t.Fatalf("NewMachine with TaskTakeContract 0 = %v, want no error", err)
	}
	deps.TaskTakeContract = -1
	if m, err := NewMachine(h.ctx, deps, queuedClaim()); m != nil || err == nil || !strings.Contains(err.Error(), "task take contract") {
		t.Fatalf("NewMachine with TaskTakeContract -1 = %v, %v; want a task take contract error and no machine", m, err)
	}
}
