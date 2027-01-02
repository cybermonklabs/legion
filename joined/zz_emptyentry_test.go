package rolescenarios

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The list of an undelivered event's projects has an entry that names none. Nobody can say whom it may be shown to.
func TestZZAnUndeliveredEventWithAnEmptyProjectShowsNothing(t *testing.T) {
	r := newRig(t)
	r.privateProjects("PRIV")
	a := r.agent("ses_a").holds()
	pushed := r.pushesTo(a)
	r.dispatches("event-1", zzEventOf(t, model.RoleUndeliveredEventType, model.RoleUndeliveredEventPayload{
		EventID: 7, EventType: "issue.updated", Role: "reviewer", Keeps: 1, KeptAt: time.Now().UTC(), DroppedAt: time.Now().UTC(), Reason: "secret reason", EventProjects: []string{"ACME", ""},
	}))
	atSend, read, passes := a.zzPushes(pushed), len(a.reads()), 0
	for range 5 {
		r.clock.Pass(time.Minute)
		a.beat()
		r.pass()
		passes += a.zzPushes(pushed)
	}
	r.clock.Pass(301 * time.Second)
	r.pass()
	for _, lane := range []string{bus.LegionWakeTopic, contracts.LegionWakeSubject("*")} {
		for _, m := range r.stored(lane) {
			zzHoldsNothingHidden(t, "a wake", m)
		}
	}
	t.Logf("FACT an empty project entry: the holder reads %d copies; pushes: %d at the send, %d in five minutes; %d wakes once it is silent; %d copies wait", read, atSend, passes, r.wakes(reviewer), r.inMailbox())
	if atSend+passes+r.wakes(reviewer) != 0 {
		t.Error("RED: a message that nobody may see pushes or wakes")
	}
	if read != 0 {
		t.Errorf("the holder reads %d copies of it", read)
	}
}
