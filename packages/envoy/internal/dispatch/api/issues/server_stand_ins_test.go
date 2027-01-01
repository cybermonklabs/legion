package issues

import (
	"math"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// With no hook set, a server takes production's own steps: it starts a read worker, ends the
// keyword read that a meaning search made needless, judges a priority by the planner's statistics,
// serves one priority's page, and leaves a context and the store of display trees as they are.
func TestAServerWithNoHookSetTakesProductionsSteps(t *testing.T) {
	t.Parallel()
	server := &core.Server{}

	worked := make(chan struct{})
	server.GoReadWorker(func() { close(worked) })
	<-worked

	if server.Hooks.KeepsLosingKeywordRead() {
		t.Error("the keyword read that lost is kept")
	}
	if !Of(server).prioritySideDrops(t.Context(), []int16{0, 1, 2, 3}, true) {
		t.Error("a list that names every priority and none does not drop the rest")
	}
	server.PriorityShares.RereadAt.Store(math.MaxInt64)
	server.PriorityShares.Shares.Store(&core.PriorityShares{Levels: map[int16]float64{0: 0.1}})
	if Of(server).prioritySideDrops(t.Context(), []int16{0}, false) {
		t.Error("a list that names a tenth of the issues drops the rest")
	}
	if server.Hooks.PriorityPageIsOff() {
		t.Error("one priority's page is not served")
	}
	if got := server.Hooks.BeforeStoredHeadsRead(t.Context(), "acme/widgets", "abc"); got != t.Context() {
		t.Errorf("the read of a commit's stored heads runs under %v, want the context it was given", got)
	}
	server.Hooks.BeforeTreeStoreForAPI()()
}
