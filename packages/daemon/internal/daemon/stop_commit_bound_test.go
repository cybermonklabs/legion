package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
)

func TestTheCommitSettleFitsTheStopsLastFifth(t *testing.T) {
	t.Parallel()
	if last := stopBudget - drainOf(stopBudget); pg.CommitSettleBound > last {
		t.Fatalf("pg.CommitSettleBound = %s, longer than the stop budget's last fifth, %s: a commit the drain's end cancels would settle after the budget ran out",
			pg.CommitSettleBound, last)
	}
}
