package daemon

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

func (r *heldTaskRig) relaunchArchitect(machine *supervise.Machine, whileItIsDown ...func()) {
	r.t.Helper()
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		r.t.Fatalf("end the architect's process: %v", err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	for _, step := range whileItIsDown {
		step()
	}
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
