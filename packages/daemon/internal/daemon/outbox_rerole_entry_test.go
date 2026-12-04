package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A phase row's entry is its role's own (record.PhaseRowOf), so the tester's step of key a's agent,
// `…-implementer`, stands at the tester's entry 1 though the implementer's step reached entry 1
// too. The claim was given the implementer's entry 1 and its worker served it; the start of the
// tester's entry 1 gives the claim the tester's role (supervise.Machine.Rerole), which starts the
// claim's entry numbers over in the write that stores the role. So between that re-role and the
// task the start hands the claim (the outbox's beforeStartTask), the claim the record holds reads
// as owed the tester's entry 1 (workflow.OwedEntry over record.Store.RoleRun), and once the start
// has queued the tester's task it reads as level. Before the start the claim, given the
// implementer's entry 1, reads as level with the tester's entry too, which is the number the
// re-role must not carry over. The claims are the rig's database's, the claim store the record
// reads.
func TestAReroledClaimIsOwedTheNewRolesEntryUntilItsStartQueuesTheTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, _, pool := reroleRunner(t, phase.Testing, "testing")
	const issueKey = "LEGION-208"
	keyed := mustClaimToken(t, issueKey, claim.RoleImplementer)
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 1})
	st := runner.trees.(*store.Store)
	sup.deps.Store, sup.store = st, st
	machine := readyKeyedClaim(t, sup, keyed, claim.RoleImplementer, "ses-a", "/tmp/a.jsonl")
	// The worker's own connection: the implementer's task reaches its agent, a turn of that task
	// confirms it, and the turn's end retires it served.
	sup.deps.Conns.(*fake.Conns).Register(keyed, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: keyed, Task: "Implement it.", ID: "outbox:70", Row: 70,
		Phase: phase.Implementing, Generation: 1, Entry: 1}); err != nil {
		t.Fatalf("hand the implementer its entry 1: %v", err)
	}
	testwait.Eventually(t, "the implementer's task to reach its agent", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: keyed, DeliveryID: "outbox:70"},
		supervise.StreamTurnEnd{Claim: keyed},
		supervise.RequestSuspend{Claim: keyed, By: supervise.SuspendedByDaemon, Reason: "its step ended"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if held := machine.Claim(); held.GivenEntry != 1 || held.ServedEntry != 1 || held.State != supervise.StateSuspended {
		t.Fatalf("the implementer's claim is %s, given entry %d and served entry %d, want it suspended, given and served entry 1: the case's premise",
			held.State, held.GivenEntry, held.ServedEntry)
	}
	issue := readIssue(t, pool, issueKey)
	// owed reads the tester's run of the key's claim as the record holds it, in a transaction of
	// its own, and answers whether that run is owed the tester's entry 1.
	owed := func() bool {
		t.Helper()
		run, err := store.ReadOnly(context.Background(), pool, "read the tester's run of the key's claim", func(ctx context.Context, tx pgx.Tx) (record.RoleRun, error) {
			return runner.records.RoleRun(ctx, tx, keyed, issueKey, claim.RoleTester, issue.Generation)
		})
		if err != nil {
			t.Fatalf("read the tester's run of %s: %v", keyed, err)
		}
		return workflow.OwedEntry(run, *issue, 1)
	}
	if owed() {
		t.Fatal("before the tester's start the claim, given the implementer's entry 1, reads as owed the tester's entry 1: the case's premise is that it reads level")
	}

	var owedBeforeTask, reached bool
	runner.beforeStartTask = func(context.Context, record.OutboxRow, record.SuperviseRequest) {
		reached, owedBeforeTask = true, owed()
	}
	start := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleTester, Claim: keyed,
		Phase: phase.Testing, Entry: 1, Task: "Test it.", Generation: 1}, time.Now())
	start.ID = 71
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("the tester's start: %v", err)
	}
	if held := machine.Claim(); !reached || held.Role != claim.RoleTester {
		t.Fatalf("the start reached its task's hand-over %t with the claim holding the role %s, want the hand-over reached on the tester's role: the case's premise",
			reached, held.Role)
	}
	if !owedBeforeTask {
		t.Fatal("after the re-role and before the tester's task, the record read the claim as level with the tester's entry 1, want it owed that entry: the implementer's number was carried over")
	}
	if p := machine.Claim().Pending; p == nil || p.Entry != 1 || p.Phase != phase.Testing {
		t.Fatalf("after the tester's start the claim holds %+v, want the tester's task of entry 1 queued", p)
	}
	if owed() {
		t.Fatal("after the tester's task was queued the record still reads the claim as owed the tester's entry 1, want it level")
	}
}
