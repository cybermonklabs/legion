package admit

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestARetiredWorkersSlotIsNotRepaired(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-240", "LEGION-241"
	stopped := func(t *testing.T, state supervise.ClaimState, suspendedBy supervise.SuspendSource) *pgxpool.Pool {
		t.Helper()
		pool := migratedPool(t)
		seedSlotRepairRow(t, pool, slotRepairRow{root: root, key: member, stands: phase.Testing, generation: 1,
			state: state, suspendedBy: suspendedBy, taskGeneration: 1, confirmed: true})
		return pool
	}
	elsewhere := intake.DispatchIssue{Key: "LEGION-900", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
		Status: "todo", Title: "an issue of another team", Rank: "Z"}

	pool := stopped(t, supervise.StateRetired, "")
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
		if got := startsOf(t, pool, member); len(got) != 0 {
			t.Fatalf("after %s the tester of %s has the start rows %+v, want none: the operator stopped that worker, so its claim is retired and no pass starts its phase again",
				pass.name, member, got)
		}
		if !holdsSlot(t, pool, member) {
			t.Fatalf("after %s the slots are %#v, want %s to keep its own: the stop leaves the slot held with no worker in it until a start of the workflow's own",
				pass.name, slots(t, pool), member)
		}
	}

	resumable := stopped(t, supervise.StateSuspended, supervise.SuspendedByDaemon)
	resumableAdmission := quiet(t, 1)
	applyMirrored(t, resumable, resumableAdmission, "dispatch-1", elsewhere, resumableAdmission.engine)
	rows := startsOf(t, resumable, member)
	owed := owedStarts(t, resumable, member)
	if len(rows) != 1 || len(owed) != 1 || owed[0].role != claim.RoleTester || owed[0].task == "" {
		t.Fatalf("the suspended tester of %s has the start rows %+v, want the one carrying a task, the tester's, marked for the issue's slot: the repair acts on this fixture, so what the retired run above reads is the claim's state",
			member, rows)
	}
}
