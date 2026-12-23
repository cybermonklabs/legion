package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A start's task names a decision a person made while nobody in the root's tree could hear it, and
// the root's architect takes it: it takes the task's card, so the architect has been told. The
// write recording that confirmation is the one that tells the decision (store.tellKeptDecisions),
// and it can fail while the turn goes on. The daemon then cannot record that it told, so the
// decision must be named again rather than lost: the tree's rule is that a person's decision is
// never lost and that telling it twice is the lesser fault (the architect's decision on #2163,
// review round cap, 31 October 2026). What this test holds is that the decision is told again,
// never zero times, so a failed write cannot lose it.
//
// Here the server refuses the write (a trigger's SQLSTATE P0001), which the claim's machine sorts
// as refused under fault.ClaimWrite: it reads the claim's row and builds itself again over it, so
// the task stands unconfirmed with its publication standing and still holds the decision, and the
// claim's writes then wait one probe interval. The card was read once, so no take of that
// publication comes again: the bound for the take runs out, charged, and the task is published
// again under its key, which the listener answers as a repeat of the message the agent holds; the
// bound runs out once more, and the task goes under a key of its own built from the repeat's event
// id, saying it is the same task again (supervise's noTake, Delivery.Again). That message, under
// the same delivery id, is what tells the decision again, and its take's write tells it. While the
// task holds the decision, a start of the root composed meanwhile names nothing (record's
// keptCounts): the root's next start is not the path. The machines' clock stands still, so the
// whole turn falls inside the window, and the test moves it past the window's end before the
// claim's first decision after it.
func TestADecisionToldInATurnWhoseConfirmationFailedIsToldAgain(t *testing.T) {
	t.Parallel()
	turn := toldInATurnWhoseConfirmationIsRefused(t)
	r, machine := turn.rig, turn.machine
	turn.repairAfterTheWindow(t)

	r.wantHeldBy(turn.ref, turn.sent)
	if got := machine.Claim(); got.Pending == nil || got.Pending.ID != turn.sent || !got.Pending.ConfirmedAt.IsZero() ||
		(got.State != supervise.StateReady && got.State != supervise.StateIdle) {
		t.Fatalf("the architect after the window is %s holding %+v, want it out of a turn holding %s unconfirmed: the refused write took no take",
			got.State, got.Pending, turn.sent)
	}

	// The bound for the take runs out: the task is published again under its key, a repeat.
	if fired := turn.clock.fireKind(supervise.TimerTurn); fired != 1 {
		t.Fatalf("firing the bound for the take ran %d timers, want 1", fired)
	}
	machine.Wait()
	tasks := tasksOf(r.sup).to(r.token)
	if len(tasks) != 2 || tasks[1].DeliveryID != turn.sent || tasks[1].DedupeKey != turn.sent || tasks[1].EventID != "" {
		t.Fatalf("the architect was published %#v, want the task published again under its key %s, answered as a repeat", tasks, turn.sent)
	}
	r.wantHeldBy(turn.ref, turn.sent)

	// It runs out again after the repeat: the task goes under a key of its own, a message the
	// agent is shown again, naming the decision under the same delivery id.
	if fired := turn.clock.fireKind(supervise.TimerTurn); fired != 1 {
		t.Fatalf("firing the bound for the take after the repeat ran %d timers, want 1", fired)
	}
	machine.Wait()
	tasks = tasksOf(r.sup).to(r.token)
	if len(tasks) != 3 {
		t.Fatalf("the architect was published %#v, want a third publish once the bound after the repeat ran out", tasks)
	}
	again := tasks[2]
	if again.DeliveryID != turn.sent || !strings.HasPrefix(again.DedupeKey, turn.sent+".") || again.EventID == "" ||
		!strings.Contains(again.Message, turn.ref) {
		t.Fatalf("the third publish is %#v, want delivery %s under a key of its own, stored, naming %s", again, turn.sent, turn.ref)
	}
	if p := machine.Claim().Pending; p == nil || p.ID != turn.sent || !p.Again || p.PublishKey != again.DedupeKey {
		t.Fatalf("the architect holds %+v, want %s sent again under %s", p, turn.sent, again.DedupeKey)
	}

	// The agent takes that card, and its confirmation's write tells the decision.
	r.turnOn(machine, turn.sent)
	if kept := keptDecisions(t, r.pool, r.records, heldTaskRoot); len(kept) != 0 {
		t.Fatalf("%s keeps %s after the take of the task sent again, want %s told by its confirmation's write", heldTaskRoot, keptRefs(kept), turn.ref)
	}
}

// refusedConfirmationTurn is the root architect's turn on a start task naming ref, whose
// confirmation the database refused: the rig, its held clock, the architect's machine, and the
// task's delivery id.
type refusedConfirmationTurn struct {
	rig     *heldTaskRig
	clock   *heldClock
	machine *supervise.Machine
	ref     string
	sent    string
}

// toldInATurnWhoseConfirmationIsRefused publishes a start task naming one kept decision to the
// root's architect, and runs its take and turn while the database refuses the telling of that
// decision. The clock stands still, so it ends inside the window the refusal opened, and its timers
// run only when the test fires them. Each bound that runs out with no take is charged a missed
// turn (supervise's noTake), and the test lets two run out: the budget holds three, so neither
// charge relaunches the architect.
func toldInATurnWhoseConfirmationIsRefused(t *testing.T) refusedConfirmationTurn {
	t.Helper()
	clock := &heldClock{at: time.Now()}
	r := newHeldTaskRig(t, func(r *heldTaskRig) {
		r.sup.deps.Clock = clock
		r.sup.deps.Limits.PromptFailures = 3
	})
	ref := "dispatch://" + heldTaskRoot + "/ask/ask-told"
	keepDecision(t, r.pool, r.records, heldTaskRoot, ref, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	r.runRow(r.enqueueStart())
	tasks := tasksOf(r.sup).to(r.token)
	if len(tasks) != 1 || !strings.Contains(tasks[0].Message, ref) {
		t.Fatalf("the architect was published %#v, want the start's task naming %s", tasks, ref)
	}

	// The confirmation's write is refused for as long as the turn lasts: the database refuses the
	// telling of the row the delivery holds.
	for _, statement := range []string{
		`create function refuse_the_tell() returns trigger language plpgsql as $$
			begin raise exception 'the confirmation''s write did not commit'; end $$`,
		`create trigger refuse_the_tell before delete on parked_decisions for each row execute function refuse_the_tell()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("make the confirmation's write fail: %v", err)
		}
	}
	machine, _ := r.sup.Machine(r.token)
	// The agent takes the task's card, which is what confirms the delivery (supervise's takeTask),
	// works it, and ends the turn.
	sent := machine.Claim().Pending.ID
	for _, ev := range tookAndWorked(r.token, machine.Claim().Generation, tasks[0].EventID) {
		_ = machine.Handle(r.ctx, ev)
		testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
	}
	for _, statement := range []string{
		"drop trigger refuse_the_tell on parked_decisions",
		"drop function refuse_the_tell()",
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("let the store take writes again: %v", err)
		}
	}
	return refusedConfirmationTurn{rig: r, clock: clock, machine: machine, ref: ref, sent: sent}
}

// repairAfterTheWindow moves the clock past the window and makes the claim's first decision after
// it: the sweep's observation of the architect's process.
func (turn refusedConfirmationTurn) repairAfterTheWindow(t *testing.T) {
	t.Helper()
	r := turn.rig
	turn.clock.advance(r.sup.deps.Timeouts.Probe)
	if err := turn.machine.Handle(r.ctx, aliveObservation(turn.machine)); err != nil {
		t.Fatalf("observe the architect's process after the window: %v", err)
	}
	testwait.Returns(t, "the architect's machine's decisions in flight to end", turn.machine.Wait)
}
