package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAStoppedWorkersSlotIsRepairedOnce(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-240", "LEGION-241"
	pool := migratedPool(t)
	seedSlotRepairRow(t, pool, slotRepairRow{root: root, key: member, stands: phase.Testing, generation: 1,
		state: supervise.StateQueued, taskGeneration: 1, confirmed: true})
	elsewhere := intake.DispatchIssue{Key: "LEGION-900", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
		Status: "todo", Title: "an issue of another team", Rank: "Z"}

	admission := quiet(t, 1)
	for _, pass := range []struct {
		name string
		run  func()
	}{
		{name: "the pass a Dispatch fact drives", run: func() { applyMirrored(t, pool, admission, "dispatch-1", elsewhere, admission.engine) }},
		{name: "the reconciliation tick", run: func() { tick(t, pool, admission, "tick-1") }},
		{name: "the boot's read", run: func() { reconcile(t, pool, admission, nil) }},
	} {
		pass.run()
		rows := startsOf(t, pool, member)
		owed := owedStarts(t, pool, member)
		if len(rows) != 1 || len(owed) != 1 || owed[0].role != claim.RoleTester || owed[0].task == "" {
			t.Fatalf("after %s the tester of %s has the start rows %+v, owed %+v; want the one start the first pass wrote, carrying the tester's task, held for the issue's slot: the stop left the claim queued, which the repair starts again once",
				pass.name, member, rows, owed)
		}
		if !holdsSlot(t, pool, member) {
			t.Fatalf("after %s the slots are %#v, want %s to keep its own", pass.name, slots(t, pool), member)
		}
	}
}
