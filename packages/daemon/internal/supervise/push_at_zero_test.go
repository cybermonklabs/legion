package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAPushClaimAtZeroWritesNoValueAndArmsNoTakeTimerOnAnyEvent(t *testing.T) {
	for _, state := range []ClaimState{StateReady, StateIdle, StateWorking} {
		events := []struct {
			name string
			make func(*harness) Event
		}{
			{"hello", func(h *harness) Event {
				h.conn.SetStreaming(state == StateWorking)
				return StreamHello{Claim: h.token, Generation: h.generation(), BacklogWhole: true}
			}},
			{"close", func(h *harness) Event { return StreamClosed{Claim: h.token} }},
			{"turn start", func(h *harness) Event { return StreamTurnStart{Claim: h.token} }},
			{"turn end", func(h *harness) Event { return StreamTurnEnd{Claim: h.token} }},
			{"ready", func(h *harness) Event {
				return RequestReady{Claim: h.token, Generation: h.generation(), Session: h.claim().Session}
			}},
			{"deadline", func(h *harness) Event {
				generation := h.generation()
				h.m.mu.Lock()
				h.m.timers[TimerRegistration] = armed{seq: 1}
				h.m.mu.Unlock()
				return Timer{Claim: h.token, Generation: generation, Kind: TimerRegistration, Seq: 1}
			}},
			{"sweep", func(h *harness) Event {
				return RuntimeObservation{Observation: runtime.Observation{Kind: runtime.Alive, Locator: h.locator()}}
			}},
		}
		for _, event := range events {
			t.Run(string(state)+"/"+event.name, func(t *testing.T) {
				h := newBareHarness(t)
				values := newMemTaskValues()
				h.deps.TaskValues = values
				withWaits(&h.deps)
				if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
					t.Fatal(err)
				}
				h.start(queuedClaim())
				h.reach(state)
				if err := h.handle(event.make(h)); err != nil {
					t.Fatal(err)
				}
				if writes := values.written(); len(writes) != 0 {
					t.Errorf("wrote task values at zero: %+v", writes)
				}
				if deletes := values.deleted(); len(deletes) != 0 {
					t.Errorf("deleted task values at zero: %v", deletes)
				}
				for _, kind := range []TimerKind{TimerTake, TimerTurnStart, TimerFinish, TimerReport, TimerRegistration} {
					if h.armed(kind) {
						t.Errorf("armed %s at zero", kind)
					}
				}
			})
		}
	}
}
