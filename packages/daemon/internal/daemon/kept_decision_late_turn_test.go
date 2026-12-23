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

const heldTaskTurnBound = 5 * time.Second

func heldTaskClock(clock *heldClock) heldTaskOption {
	return func(r *heldTaskRig) {
		r.sup.deps.Clock = clock
		r.sup.deps.Timeouts.RPC = heldTaskTurnBound
	}
}

// A root architect's start task names a decision a person made while nobody in the root's tree
// could hear it, and the turn that serves the task starts late: Oh My Pi acknowledges the prompt,
// spends longer than the five-second wait on its pre-turn work, so the daemon takes the task back
// under its id (supervise's noTurn), and the next send of it is answered busy, because Oh My Pi
// is preparing that very turn. When the turn starts it is the first prompt's, still outstanding
// (supervise.Machine.outstanding), so it confirms the task, and the write that records the
// confirmation tells the decision the task's delivery holds (store's tellKeptDecisions): its row
// goes. The prompt's result settles the task, and nothing names the decision again — neither the
// turn's end, nor the catch-up of the architect's next launch, nor the next start sent to it.
//
// Before, the late start confirmed nothing, the row stayed held by the delivery, and the task was
// sent again at the turn's end, naming the decision once more: dispatch://INFRA-3135 measured the
// same `decided` notice four times from 05:52Z, and again in a catch-up at 05:55:02Z
// (dispatch://INFRA-3276, spec version 26).
func TestAKeptDecisionToldInALateTurnIsToldOnce(t *testing.T) {
	t.Parallel()
	clock := &heldClock{}
	r := newHeldTaskRig(t, heldTaskClock(clock))
	ref := "dispatch://" + heldTaskRoot + "/ask/ask-late-turn"
	keepDecision(t, r.pool, r.records, heldTaskRoot, ref, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	r.runRow(r.enqueueStart())
	machine, _ := r.sup.Machine(r.token)

	prompts := r.conn.Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, ref) {
		t.Fatalf("the architect was prompted %#v, want the start's task naming %s", prompts, ref)
	}
	first := prompts[0].DeliveryID
	acknowledged := r.pending()
	if acknowledged == nil || acknowledged.ID != first || acknowledged.DeliveredAt.IsZero() || !acknowledged.ConfirmedAt.IsZero() {
		t.Fatalf("the architect holds %#v, want the task acknowledged as %s and not yet confirmed", acknowledged, first)
	}
	if named := r.named(*acknowledged); len(named.Decisions) != 1 || named.Decisions[0].Ref != ref {
		t.Fatalf("the delivery names %#v, want %s", named.Decisions, ref)
	}
	r.wantHeldBy(ref, first)

	if fired := clock.fire(heldTaskTurnBound); fired != 1 {
		t.Fatalf("firing the wait for the turn ran %d timers, want 1", fired)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	taken := r.pending()
	if taken == nil || taken.ID != first || !taken.ConfirmedAt.IsZero() {
		t.Fatalf("the architect holds %#v after the wait ran out, want the task back under its id %s, unconfirmed", taken, first)
	}
	r.wantHeldBy(ref, taken.ID)

	r.conn.FailPrompt(keptBusy)
	if err := machine.Handle(r.ctx, aliveObservation(machine)); err != nil {
		t.Fatalf("post the sweep's observation: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	r.conn.FailPrompt(nil)
	prompts = r.conn.Prompts()
	if len(prompts) != 2 || prompts[1].DeliveryID != first || !strings.Contains(prompts[1].Message, ref) {
		t.Fatalf("the architect was prompted %#v, want the task sent once more under its id %s", prompts, first)
	}

	if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: r.token}); err != nil {
		t.Fatalf("start the late turn: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if confirmed := r.pending(); confirmed == nil || confirmed.ConfirmedAt.IsZero() {
		t.Fatalf("the architect holds %#v in the late turn, want its task confirmed by the turn of its outstanding prompt %s",
			confirmed, first)
	}
	if kept := keptDecisions(t, r.pool, r.records, heldTaskRoot); len(kept) != 0 {
		t.Fatalf("%s keeps %s after the late turn confirmed the task, want %s told by the confirmation's write and its row gone",
			heldTaskRoot, keptRefs(kept), ref)
	}

	for _, ev := range []supervise.Event{
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: first, AgentInvoked: true},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	}
	if pending := r.pending(); pending != nil {
		t.Fatalf("the architect still holds %#v, want the task settled by its prompt's result", pending)
	}
	if stored := r.storedDelivery(); stored != nil {
		t.Fatalf("the store still holds %#v, want the settled task gone", stored)
	}
	if prompts := r.conn.Prompts(); len(prompts) != 2 {
		t.Fatalf("the architect was prompted %d times, want the two sends before the turn and none after it: %#v", len(prompts), prompts)
	}

	later := "dispatch://" + heldTaskRoot + "/ask/ask-after-the-turn"
	keepDecision(t, r.pool, r.records, heldTaskRoot, later, time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC))
	r.readmit()
	r.runRow(r.enqueueStart())
	prompts = r.conn.Prompts()
	if len(prompts) != 3 || !strings.Contains(prompts[2].Message, later) || strings.Contains(prompts[2].Message, ref) {
		t.Fatalf("the architect was prompted %#v, want the next start's task naming %s and not %s", prompts, later, ref)
	}
	r.turnOn(machine, prompts[2].DeliveryID)
	if kept := keptDecisions(t, r.pool, r.records, heldTaskRoot); len(kept) != 0 {
		t.Fatalf("%s keeps %s after the next start's turn, want nothing", heldTaskRoot, keptRefs(kept))
	}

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
	for _, prompt := range r.conn.Prompts()[2:] {
		if strings.Contains(prompt.Message, ref) {
			t.Fatalf("the prompt %q names %s, which the late turn told", prompt.Message, ref)
		}
	}
}

func (r *heldTaskRig) turnOn(machine *supervise.Machine, delivery string) {
	r.t.Helper()
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: delivery, AgentInvoked: true},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T: %v", ev, err)
		}
		testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	}
	if pending := r.pending(); pending != nil {
		r.t.Fatalf("the architect still holds %#v after the turn on %s, want it settled", pending, delivery)
	}
}

func (r *heldTaskRig) wantHeldBy(ref, delivery string) {
	r.t.Helper()
	kept := keptDecisions(r.t, r.pool, r.records, heldTaskRoot)
	if len(kept) != 1 || kept[0].Ref != ref || kept[0].HeldBy.Claim != string(r.token) || kept[0].HeldBy.Delivery != delivery {
		r.t.Fatalf("%s keeps %#v, want %s alone, held by %s's delivery %s", heldTaskRoot, kept, ref, r.token, delivery)
	}
}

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
