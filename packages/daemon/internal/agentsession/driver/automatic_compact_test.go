//go:build linux

package driver

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type heldAutomaticAdmission struct {
	sessionlog.Log
	captured chan sessionlog.AutomaticWindow
	release  chan struct{}
	once     sync.Once
}

func (l *heldAutomaticAdmission) ReserveAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, window sessionlog.AutomaticWindow) (sessionlog.AutomaticReservation, error) {
	l.captured <- window
	var blocked bool
	l.once.Do(func() { blocked = true })
	if blocked {
		select {
		case <-l.release:
		case <-ctx.Done():
			return sessionlog.AutomaticReservation{}, ctx.Err()
		}
	}
	return l.Log.ReserveAutomaticCompaction(ctx, sid, epoch, window)
}

func TestAutomaticReservationHeadMoved(t *testing.T) {
	t.Parallel()
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "input", true: "stop"}[stop], func(t *testing.T) {
			t.Parallel()
			var summaries atomic.Int32
			var log *heldAutomaticAdmission
			r, sid := softSummaryRigWithMode(t, func(context.Context) (agentloop.CallResult, error) {
				summaries.Add(1)
				return say("summary"), nil
			}, func(r *rig, c *Config) {
				log = &heldAutomaticAdmission{Log: r.log, captured: make(chan sessionlog.AutomaticWindow, 4), release: make(chan struct{})}
				c.Log = log
				c.ModelTime = 30 * time.Second
			})
			first := testwait.Receive(t, "the captured automatic window", log.captured)
			var committed int64
			if stop {
				ev := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-before-admission"})
				seq, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, ev, sessionlog.AppendOpts{})
				if err != nil {
					t.Fatal(err)
				}
				committed = seq
			} else {
				committed = r.send(sid, "new-input", "new input while admission is paused")
			}
			if committed <= first.HeadSeq {
				t.Fatalf("committed seq %d did not advance captured head %d", committed, first.HeadSeq)
			}
			close(log.release)
			if stop {
				// The turn's tool ran, so the stop waits for this executor's evidence, which a rig
				// with no delegated cgroup cannot give. A reboot's fence ends that wait.
				r.await(sid, "the driver to ask for evidence", kind(event.KindEvidenceAsked))
				r.fenceByNewBoot(sid)
				r.await(sid, "the stop to complete", kind(event.KindStopComplete))
				head := r.head(sid)
				if summaries.Load() != 0 || head.AutomaticCompaction != nil {
					t.Fatalf("stop sent %d summary requests and left reservation %+v", summaries.Load(), head.AutomaticCompaction)
				}
				return
			}
			second := testwait.Receive(t, "the newly captured automatic window", log.captured)
			if second.HeadSeq < committed || second.HeadSeq == first.HeadSeq {
				t.Fatalf("retried stale head %d after input %d; next head %d", first.HeadSeq, committed, second.HeadSeq)
			}
			r.await(sid, "the automatic compaction checkpoint", func(ev event.Event) bool {
				return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen
			})
			if summaries.Load() != 1 {
				t.Fatalf("sent %d summary requests; want one from the recaptured window", summaries.Load())
			}
		})
	}
}
