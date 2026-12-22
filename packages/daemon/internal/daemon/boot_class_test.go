package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// X3: a boot step that takes the fact lock opens in the facts class, not in the boot class its
// caller names.
func TestTheBootTransactionThatTakesTheFactLockCountsAsFacts(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := refusalWorkflow(pool, quietLogger())
	w.engine = w.handlers[0].(*workflow.Engine)
	w.dispatchProject = "LEGION"
	before := pool.PG().ClassCounts()
	if err := w.openUncountedRuns(pg.Track(context.Background(), pg.ClassBoot)); err != nil {
		t.Fatal(err)
	}
	after := pool.PG().ClassCounts()
	facts := after[pg.ClassFacts].Wait.Count - before[pg.ClassFacts].Wait.Count
	boot := after[pg.ClassBoot].Wait.Count - before[pg.ClassBoot].Wait.Count
	if facts != 1 || boot != 0 {
		t.Fatalf("boot's fact-lock transaction: facts acquisitions=%d boot acquisitions=%d, want 1 and 0", facts, boot)
	}
	if after[pg.ClassFacts].InUse != 0 {
		t.Fatalf("boot's fact-lock transaction left %d facts connections in use", after[pg.ClassFacts].InUse)
	}
}
