package driver

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func requestCompaction(t *testing.T, r *rig, sid uuid.UUID, delivery string) int64 {
	t.Helper()
	seq, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: delivery, Method: event.MethodShake}), sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func compactionOutcome(t *testing.T, ev event.Event) bool {
	switch ev.Kind {
	case event.KindCompactionFailed, event.KindSessionEnded:
		return true
	case event.KindCheckpoint:
		return decode[event.Checkpoint](t, ev).Method != event.MethodOpen
	}
	return false
}

func outcomesAfter(t *testing.T, r *rig, sid uuid.UUID, seq int64) []event.Event {
	var out []event.Event
	for _, ev := range r.events(sid) {
		if ev.Seq > seq && compactionOutcome(t, ev) {
			out = append(out, ev)
		}
	}
	return out
}

// A compaction request whose outcome is not in the log when a driver takes the session still ends
// in exactly one outcome: that driver writes it, and a driver after that writes none. "retained":
// turn 1 leaves a window to compact, the driver dies once it decided the compaction, and the next
// one runs it from the same boundary. "skip": a first request already compacted everything, so the
// second finds nothing to compact, and the driver dies before it records that. "released": the
// same request reaches a session no driver holds. "fresh": a request reaches a new session before
// any driver took it; the open checkpoint the driver writes is no outcome of it. Control: a driver
// that does not answer the lost request at acquire writes no outcome in "skip", "released" and
// "fresh".
func TestACompactionRequestOutlivesItsDriver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		turn, compact bool
		die           bool
		want          event.Kind
	}{
		{"retained", true, false, true, event.KindCheckpoint},
		{"skip", true, true, true, event.KindCompactionFailed},
		{"released", true, true, false, event.KindCompactionFailed},
		{"fresh", false, false, false, event.KindCompactionFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{lease: time.Second})
			r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake]\n---\nYou code.\n")
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				return say("answered " + req.lastUser()), nil
			}
			sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
			if tc.turn {
				r.send(sid, "first", "first")
				_, stopFirst := r.start("driver-first", nil)
				r.await(sid, "turn 1 to end", turnEnded(1))
				if tc.compact {
					earlier := requestCompaction(t, r, sid, "c0")
					r.await(sid, "the first request's checkpoint", func(ev event.Event) bool { return ev.Seq > earlier && compactionOutcome(t, ev) })
				}
				stopFirst()
			}

			var request int64
			if tc.die {
				log := newDyingLog(r.log)
				_, stopDying := r.start("driver-dying", func(c *Config) {
					c.Log = log
					c.Stepped = func(id uuid.UUID, _ core.State, ev core.Event) {
						if _, ok := ev.(core.ContextFull); ok && id == sid {
							log.dead.Store(true)
						}
					}
				})
				request = requestCompaction(t, r, sid, "c1")
				testwait.Eventually(t, "the driver to die at the request", log.dead.Load)
				stopDying()
			} else {
				request = requestCompaction(t, r, sid, "c1")
			}
			if got := outcomesAfter(t, r, sid, request); len(got) != 0 {
				t.Fatalf("the request has %d outcomes before the next driver, want none", len(got))
			}

			_, stopNext := r.start("driver-next", nil)
			first := r.await(sid, "the request's outcome from the next driver", func(ev event.Event) bool {
				return ev.Seq > request && compactionOutcome(t, ev)
			})
			if first.Kind != tc.want {
				t.Fatalf("the request ended with %s, want %s", first.Kind, tc.want)
			}
			if tc.want == event.KindCompactionFailed {
				if b := decode[event.CompactionFailed](t, first); b.Reason != event.ReasonNothingToCompact {
					t.Fatalf("the request failed for %q, want %q", b.Reason, event.ReasonNothingToCompact)
				}
			}
			stopNext()

			r.start("driver-last", nil)
			last := 1
			if tc.turn {
				last = 2
			}
			r.send(sid, "second", "second")
			r.await(sid, "the last turn to end", turnEnded(last))
			if got := outcomesAfter(t, r, sid, request); len(got) != 1 {
				t.Fatalf("the request has %d outcomes after two restarts, want one", len(got))
			}
		})
	}
}
