package searchkit

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

// With no hook set, a meaning search keeps production's graphs, budgets, helpers, shares and
// statements.
func TestAMeaningSearchWithNoHookSetTakesProductionsSteps(t *testing.T) {
	t.Parallel()
	server := Of(&core.Server{})

	for _, arm := range meaningVectorArmKinds {
		if got := server.meaningGraphKindOf(arm); got.ExactBound != arm.graph.ExactBound || got.L != arm.graph.L {
			t.Errorf("the graph of %s takes the bound %d and the depth %d, want %d and %d", arm.name, got.ExactBound, got.L, arm.graph.ExactBound, arm.graph.L)
		}
		if got, want := server.meaningFilteredBudgetOf(arm), meaningFilteredBudgets[arm.graph.Key]; got != want {
			t.Errorf("the filtered budget of %s is %+v, want %+v", arm.name, got, want)
		}
	}
	if got := server.aroundMeaningHelpers(meaningQueueHelpers); got != meaningQueueHelpers {
		t.Errorf("a search starts %d helpers, want %d", got, meaningQueueHelpers)
	}
	shared := &meaningItem{}
	for _, role := range []core.MeaningRole{meaningConn0, meaningFirstHelper} {
		queue := &meaningQueue{s: server.Server, shared: []*meaningItem{shared}, held: 1}
		if queue.pick(role) != shared {
			t.Errorf("the connection of role %d leaves a shared item", role)
		}
	}
	queue := &meaningQueue{s: server.Server}
	if snapshot, settings := queue.beforeArmsOpen("00000003-1", "set local a = 1"); snapshot != "00000003-1" || settings != "set local a = 1" {
		t.Errorf("a helper imports %q under %q, want the search's snapshot and its own settings", snapshot, settings)
	}
	if got := queue.aroundColdTimeout(meaningColdBudget, 2*meaningColdBudget); got != meaningColdBudget {
		t.Errorf("a cold walk has %s, want its budget %s", got, meaningColdBudget)
	}
	if queue.aroundMissing(false) {
		t.Error("a graph that is missing leaves out its project")
	}
	if got := queue.aroundItemSQL("select 1"); got != "select 1" {
		t.Errorf("an item runs %q, want its own statement", got)
	}
}
