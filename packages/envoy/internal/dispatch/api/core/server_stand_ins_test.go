package core

import (
	"math"
	"testing"
)

// With no hook set, a server takes production's own steps: it starts a read worker, ends the
// keyword read that a meaning search made needless, judges a priority by the planner's statistics,
// serves one priority's page, and leaves a context and the store of display trees as they are.
func TestAServerWithNoHookSetTakesProductionsSteps(t *testing.T) {
	t.Parallel()
	server := &Server{}

	worked := make(chan struct{})
	server.GoReadWorker(t.Context(), func() { close(worked) })
	<-worked

	if server.Hooks.keepsLosingKeywordRead() {
		t.Error("the keyword read that lost is kept")
	}
	if !server.prioritySideDrops(t.Context(), []int16{0, 1, 2, 3}, true) {
		t.Error("a list that names every priority and none does not drop the rest")
	}
	server.PriorityShares.rereadAt.Store(math.MaxInt64)
	server.PriorityShares.shares.Store(&priorityShares{levels: map[int16]float64{0: 0.1}})
	if server.prioritySideDrops(t.Context(), []int16{0}, false) {
		t.Error("a list that names a tenth of the issues drops the rest")
	}
	if server.Hooks.PriorityPageIsOff() {
		t.Error("one priority's page is not served")
	}
	if got := server.Hooks.beforeStoredHeadsRead(t.Context(), "acme/widgets", "abc"); got != t.Context() {
		t.Errorf("the read of a commit's stored heads runs under %v, want the context it was given", got)
	}
	server.Hooks.beforeTreeStore()()
}
