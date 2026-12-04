package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
// has queued the tester's task it reads as level. Before the start the claim holds the
// implementer's role, so the record reads it as given none of the tester's entries
// (supervise.EntriesCount) and owed the tester's entry 1 already; once the re-role has stored the
// tester's role, the numbers starting over is what keeps it owed, since the implementer's entry 1
// it was given is level with the tester's entry and must not be carried over. The claims are the
// rig's database's, the claim store the record reads.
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
	// The worker's own connection (launchedClaimAs): the implementer's task reaches its agent, a
	// turn of that task confirms it, and the turn's end retires it served.
	machine := launchedClaimAs(t, sup, issueKey, issueKey, claim.RoleImplementer, "ses-a", keyed)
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
	if !owed() {
		t.Fatal("before the tester's start the claim, which holds the implementer's role, reads as level with the tester's entry 1, want it owed: the implementer's entry 1 is none of the tester's (supervise.EntriesCount)")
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

// A claim that runs nothing keeps the task it held through its let-go, to send again, and the task
// of an entry names its phase: a step of a role the deployment defines runs as phase.Step whatever
// its role (plan.RunsAs), so two roles' tasks there name one phase. Here key a's claim,
// `…-implementer`, failed while it held the reviewer's role and an unconfirmed reviewer task of
// phase step at entry 2, and its issue, retried, stands at phase step with the implementer's step of
// key a at the implementer's entry 2. The implementer's start gives the claim the implementer's
// role (supervise.Machine.Rerole), which retires the reviewer's task in the same decision: the
// start's retry of the failed claim holds the implementer's task of entry 2, the claim records
// that entry as given from that task's queue, with its handshake, and no reviewer task is left.
// Kept, the reviewer's task would read as the start's own work (the outbox's keepsStartTask): the
// start would hold its own task back, record the implementer's entry 2 as given
// (supervise.Machine.EntryGiven), and the retry would hand the agent the reviewer's task.
func TestAReroleRetiresTheEarlierRolesTaskSoTheStartHandsTheNewRolesOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, _, pool := reroleRunner(t, phase.Step, "in_progress")
	const issueKey = "LEGION-208"
	keyed := mustClaimToken(t, issueKey, claim.RoleImplementer)
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 2})
	const reviewerTask = "outbox:70"
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: issueKey, Issue: issueKey,
		Role: claim.RoleReviewer, Generation: 1, ServingGeneration: 1, State: supervise.StateFailed, Session: "ses-a",
		SessionFile: t.TempDir() + "/session.jsonl", GivenEntry: 2, ServedEntry: 1,
		Pending: &supervise.Delivery{ID: reviewerTask, Task: "Review it.", Phase: phase.Step, Generation: 1, Entry: 2,
			QueuedAt: time.Now().UTC()}}, "")
	if err != nil {
		t.Fatalf("create the key's claim: %v", err)
	}
	if held := machine.Claim(); held.State != supervise.StateFailed || held.Pending == nil || held.Pending.ID != reviewerTask {
		t.Fatalf("the key's claim is %s holding %+v, want it failed holding the reviewer's task %s: the case's premise", held.State, held.Pending, reviewerTask)
	}

	named, err := record.SuperviseClaimNamed("legion", issueKey, claim.RoleImplementer, keyed)
	if err != nil {
		t.Fatal(err)
	}
	start := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleImplementer, Claim: named,
		Phase: phase.Step, Entry: 2, Task: "Implement it.", Generation: 1}, time.Now())
	start.ID = 71
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("the implementer's start: %v", err)
	}
	machine.Wait()
	held := machine.Claim()
	if held.Role != claim.RoleImplementer {
		t.Fatalf("after the implementer's start the claim holds the role %s, want the implementer's", held.Role)
	}
	if p := held.Pending; p == nil || p.ID != "outbox:71" || p.Task != "Implement it." || p.Entry != 2 || p.Phase != phase.Step {
		t.Fatalf("after the implementer's start the claim holds %+v, want the implementer's task outbox:71 of entry 2: the reviewer's task %s is the earlier role's", p, reviewerTask)
	}
	if held.GivenEntry != 2 || held.Handshake.Entry != 2 || !held.Handshake.QueuedAt.Equal(held.Pending.QueuedAt) {
		t.Fatalf("the claim was given entry %d with the handshake %+v, want the implementer's entry 2 from its task's queue at %s",
			held.GivenEntry, held.Handshake, held.Pending.QueuedAt)
	}
}
