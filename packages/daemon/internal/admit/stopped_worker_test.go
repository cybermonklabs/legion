package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An operator's `legion claims stop` of a phase worker ends its session and leaves its claim
// queued with that session kept, holding its role: a claim knows no retired state, so the stop
// stands as every other end of a session stands. Admission's repair of a slot whose worker has no
// task (resumeSlottedWorkers) reaches such a claim and starts its phase again, once: the first pass
// writes the start that carries the phase's task, held for the issue's own slot
// (workflow.StartOrOwe), and every pass after it reads that start queued and writes none. The
// issue keeps its slot throughout.
//
// The fixture is one every term of the repair's rule meets. The member holds a slot, stands in a
// worker phase of a tree that runs, and owes no queued start; the claim holds the task of that phase
// and generation confirmed, which a claim that is not working no longer works
// (supervise.Delivery.StillWorked), so what the repair reads is not its older skip of a task the
// claim still has in hand.
func TestAStoppedWorkersSlotIsRepairedOnce(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-240", "LEGION-241"
	// The fixture every row of slot_repair_test.go's first group is written from
	// (seedSlotRepairRow): the root waiting in accepting while its member works, seeded with no
	// slot of its own, so the member's is the one slot the cap gives out; the member slotted
	// mid-testing at generation 1; the tester's phases row naming the entry whose work a repair
	// hands back; and the claim queued, as the stop leaves it, holding that phase's task confirmed.
	pool := migratedPool(t)
	seedSlotRepairRow(t, pool, slotRepairRow{root: root, key: member, stands: phase.Testing, generation: 1,
		state: supervise.StateQueued, taskGeneration: 1, confirmed: true})
	// The fact that drives the Dispatch pass: a todo issue of the project nobody handed to Legion,
	// which admission records nothing of and promotes nothing for (operation.applyFact), applied
	// through the mirror as the daemon applies it, whose write of the issue's row is the record the
	// pass runs for. So the repair is the only thing the pass can write for the member.
	elsewhere := intake.DispatchIssue{Key: "LEGION-900", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
		Status: "todo", Title: "an issue of another team", Rank: "Z"}

	admission := quiet(t, 1)
	for _, pass := range []struct {
		name string
		run  func()
	}{
		{name: "the pass a Dispatch fact drives", run: func() { applyMirrored(t, pool, admission, "dispatch-1", elsewhere, admission.engine) }},
		{name: "the controller tick", run: func() { tick(t, pool, admission, "tick-1") }},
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
