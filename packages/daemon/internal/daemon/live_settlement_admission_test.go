//go:build e2e

package daemon

import (
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// proofAdmissionBarrier observes the running boot's own admission debt. The fact turn's
// handoff follows the in-memory owe/paid commit hooks (intake.OnCommitBeforeNextFact), unlike
// a processed_events row read immediately after COMMIT. It is released before any outbox or
// machine wait. The isolated control-tree adapter uses the older synchronous transaction path.
func proofAdmissionBarrier(o *overrides) func(*testing.T, *supervisor) bool {
	var passes atomic.Pointer[owedPassTimer]
	owed := o.owedPasses
	o.owedPasses = func(timer *owedPassTimer) {
		passes.Store(timer)
		if owed != nil {
			owed(timer)
		}
	}
	return func(t *testing.T, s *supervisor) bool {
		t.Helper()
		release, err := s.store.Pool().FactTurn(testwait.Context(t))
		if err != nil {
			t.Fatalf("receive the applied fact's turn handoff: %v", err)
		}
		defer release()
		timer := passes.Load()
		if timer == nil {
			t.Fatal("the daemon has not handed over its owed-pass timer")
		}
		timer.mu.Lock()
		defer timer.mu.Unlock()
		return timer.owed <= timer.paid
	}
}
