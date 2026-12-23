package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldTaskTurnBound is the rig's bound for the take of a published task (supervise.Timeouts.RPC,
// TimerTurn): the five seconds of production, and a wait none of the rig's other timers is armed
// for — boot, probe and stop are a second each (newOutboxSupervisor) — so firing it fires the
// take's bound and nothing else.
const heldTaskTurnBound = 5 * time.Second

// heldTaskClock gives the rig's machines clock, whose timers run only when the test fires them,
// and heldTaskTurnBound for the bound on a published task's take.
func heldTaskClock(clock *heldClock) heldTaskOption {
	return func(r *heldTaskRig) {
		r.sup.deps.Clock = clock
		r.sup.deps.Timeouts.RPC = heldTaskTurnBound
	}
}

// A root architect's start task names a decision a person made while nobody in the root's tree
// could hear it, and the agent takes the task late: Oh My Pi spends longer than the five-second
// bound for the take on its pre-turn work, so the daemon publishes the task again under its key
// (supervise's noTake), which the listener answers as a repeat of the message it holds. The card
// the agent then takes names the event id the first publish stored, which the task still holds,
// so the take confirms the task, and the write that records the confirmation tells the decision
// the task's delivery holds (store's tellKeptDecisions): its row goes. The turn's clean end
// settles the task, and nothing names the decision again — neither the turn's end, nor the
// catch-up of the architect's next launch, nor the next start sent to it.
//
// Were the late take to confirm nothing, the row would stay held by the delivery and the task
// would go again, naming the decision each time and leaving it for a later catch-up too.
func TestAKeptDecisionToldInALateTurnIsToldOnce(t *testing.T) {
	t.Parallel()
	clock := &heldClock{}
	r := newHeldTaskRig(t, heldTaskClock(clock))
	ref := "dispatch://" + heldTaskRoot + "/ask/ask-late-turn"
	keepDecision(t, r.pool, r.records, heldTaskRoot, ref, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	r.runRow(r.enqueueStart())
	machine, _ := r.sup.Machine(r.token)

	tasks := tasksOf(r.sup).to(r.token)
	if len(tasks) != 1 || !strings.Contains(tasks[0].Message, ref) {
		t.Fatalf("the architect was published %#v, want the start's task naming %s", tasks, ref)
	}
	first, card := tasks[0].DeliveryID, tasks[0].EventID
	published := r.pending()
	if published == nil || published.ID != first || published.DeliveredAt.IsZero() || !published.ConfirmedAt.IsZero() {
		t.Fatalf("the architect holds %#v, want the task published as %s and not yet taken", published, first)
	}
	if named := r.named(*published); len(named.Decisions) != 1 || named.Decisions[0].Ref != ref {
		t.Fatalf("the delivery names %#v, want %s", named.Decisions, ref)
	}
	r.wantHeldBy(ref, first)

	// Oh My Pi's pre-turn work outlasts the bound for the take: the task is published again under
	// its id, which the listener answers as a repeat of the message the agent holds.
	if fired := clock.fire(heldTaskTurnBound); fired != 1 {
		t.Fatalf("firing the bound for the take ran %d timers, want 1", fired)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	untaken := r.pending()
	if untaken == nil || untaken.ID != first || !untaken.ConfirmedAt.IsZero() {
		t.Fatalf("the architect holds %#v after the bound ran out, want the task under its id %s, not taken", untaken, first)
	}
	r.wantHeldBy(ref, untaken.ID)
	tasks = tasksOf(r.sup).to(r.token)
	if len(tasks) != 2 || tasks[1].DeliveryID != first || tasks[1].EventID != "" || !strings.Contains(tasks[1].Message, ref) {
		t.Fatalf("the architect was published %#v, want the task published once more under its id %s as a repeat", tasks, first)
	}

	// The agent takes the first publish's card, late.
	if err := machine.Handle(r.ctx, supervise.StreamCardTaken{Claim: r.token, EventID: card}); err != nil {
		t.Fatalf("take the late card: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if confirmed := r.pending(); confirmed == nil || confirmed.ConfirmedAt.IsZero() {
		t.Fatalf("the architect holds %#v after the late take, want its task confirmed by the card of its first publish %s",
			confirmed, card)
	}
	if kept := keptDecisions(t, r.pool, r.records, heldTaskRoot); len(kept) != 0 {
		t.Fatalf("%s keeps %s after the late take confirmed the task, want %s told by the confirmation's write and its row gone",
			heldTaskRoot, keptRefs(kept), ref)
	}

	// The turn runs, the model answers, and the turn's clean end settles the task.
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token},
		workedAnswered(r.token, machine.Claim().Generation),
		supervise.StreamTurnEnd{Claim: r.token},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	}
	if pending := r.pending(); pending != nil {
		t.Fatalf("the architect still holds %#v, want the task settled by its turn's end", pending)
	}
	if stored := r.storedDelivery(); stored != nil {
		t.Fatalf("the store still holds %#v, want the settled task gone", stored)
	}
	if tasks := tasksOf(r.sup).to(r.token); len(tasks) != 2 {
		t.Fatalf("the architect was published %d tasks, want the two publishes before the take and none after it: %#v", len(tasks), tasks)
	}

	// The next start sent to the claim names what was decided since, and not what was told. Its
	// card is taken in time and its turn's end settles it, so the claim holds nothing again.
	later := "dispatch://" + heldTaskRoot + "/ask/ask-after-the-turn"
	keepDecision(t, r.pool, r.records, heldTaskRoot, later, time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC))
	r.readmit()
	r.runRow(r.enqueueStart())
	tasks = tasksOf(r.sup).to(r.token)
	if len(tasks) != 3 || !strings.Contains(tasks[2].Message, later) || strings.Contains(tasks[2].Message, ref) {
		t.Fatalf("the architect was published %#v, want the next start's task naming %s and not %s", tasks, later, ref)
	}
	r.turnOn(machine, tasks[2].DeliveryID)
	if kept := keptDecisions(t, r.pool, r.records, heldTaskRoot); len(kept) != 0 {
		t.Fatalf("%s keeps %s after the next start's turn, want nothing", heldTaskRoot, keptRefs(kept))
	}

	// The architect's next launch: its catch-up names what nobody holds, which is nothing now.
	before := machine.Claim().Generation
	r.relaunchArchitect(machine)
	launch := machine.Claim().Generation
	if launch <= before || !supervise.SaidReady(machine.Claim().State) {
		t.Fatalf("the architect after its relaunch is %s at launch %d, want it ready at a launch after %d",
			machine.Claim().State, launch, before)
	}
	ready := &workflowRuntime{pool: r.pool, records: r.records, log: quietLogger(), handlers: []intake.Handler{r.engine, r.admission}}
	if err := ready.applyTerminal(r.ctx, machine.Claim(), supervise.StateReady); err != nil {
		t.Fatalf("apply the ready of launch %d: %v", launch, err)
	}
	if !r.catchUpOf(launch) {
		t.Fatalf("no catch-up of %s was written for launch %d", heldTaskRoot, launch)
	}
	if naming := namingRef(catchUpsNaming(t, r.pool, heldTaskRoot, 0, ref)); naming != 0 {
		t.Fatalf("%d catch-ups of %s name %s, want none: the late turn told it", naming, heldTaskRoot, ref)
	}
	// Nothing published to the claim since the late take — the next start's task, and whatever
	// the relaunch published — names it either.
	for _, task := range tasksOf(r.sup).to(r.token)[2:] {
		if strings.Contains(task.Message, ref) {
			t.Fatalf("the task %q names %s, which the late take told", task.Message, ref)
		}
	}
}

// turnOn is the architect's take and turn on the task published as delivery: the card it takes,
// the run, the model's answer and the turn's end, which settles the task (tookAndWorked).
func (r *heldTaskRig) turnOn(machine *supervise.Machine, delivery string) {
	r.t.Helper()
	for _, ev := range tookAndWorked(r.token, machine.Claim().Generation, tasksOf(r.sup).eventOf(delivery)) {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T: %v", ev, err)
		}
		testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	}
	if pending := r.pending(); pending != nil {
		r.t.Fatalf("the architect still holds %#v after the turn on %s, want it settled", pending, delivery)
	}
}

// wantHeldBy fails the test unless the root keeps ref as its one decision, held by the architect's
// claim under delivery (store's holdKeptDecisions): the row the delivery's confirmation tells
// (tellKeptDecisions).
func (r *heldTaskRig) wantHeldBy(ref, delivery string) {
	r.t.Helper()
	kept := keptDecisions(r.t, r.pool, r.records, heldTaskRoot)
	if len(kept) != 1 || kept[0].Ref != ref || kept[0].HeldBy.Claim != string(r.token) || kept[0].HeldBy.Delivery != delivery {
		r.t.Fatalf("%s keeps %#v, want %s alone, held by %s's delivery %s", heldTaskRoot, kept, ref, r.token, delivery)
	}
}

// relaunchArchitect ends the architect's process as the runtime's sweep sees a process gone, which
// the supervisor answers with a launch of the same session, and brings the agent of that launch up
// as launchArchitect brings the first (bootArchitect).
func (r *heldTaskRig) relaunchArchitect(machine *supervise.Machine) {
	r.t.Helper()
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		r.t.Fatalf("end the architect's process: %v", err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	r.bootArchitect(machine, "the relaunched architect")
}

// catchUpOf is whether the outbox holds a catch-up of the root written for launch.
func (r *heldTaskRig) catchUpOf(launch uint64) bool {
	r.t.Helper()
	for _, row := range catchUpRows(r.t, r.pool, heldTaskRoot) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Fatalf("decode the catch-up %d of %s: %v", row.ID, heldTaskRoot, err)
		}
		if notice, ok := payload.(record.Notice); ok && notice.CatchUp != nil && notice.CatchUp.Launch == launch {
			return true
		}
	}
	return false
}
