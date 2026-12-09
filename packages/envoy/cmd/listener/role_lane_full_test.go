package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A lane whose forward slots are all held says so once, at ERROR, when its handler first has to
// wait for a slot, and once more, at ERROR, when at most half its slots are held again. NATS
// refuses every forward, so four slots fill with four held messages and the handler waits with a
// fifth; then forwards are stored again, the held messages end, the fifth takes a slot and ends,
// and the lane has room. Each line is written once for the spell, whatever the turnover of slots
// in it.
func TestAFullRoleLaneLogsOneErrorWhenItFillsAndOneWhenItHasRoom(t *testing.T) {
	t.Parallel()
	t.Run("slots released during the full clock read are reported full before room", fullLaneReportsFullBeforeRoom)
	t.Run("slots_freed_before_the_full_transition", fullLaneImmediatelyReportsRoom)
	harness := newListenerDeliveryHarness(t)
	const (
		role  = "full-lane"
		limit = 4
	)
	claimFor(t, harness, role, "ses_full_lane")
	var up atomic.Bool
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		if up.Load() {
			return nil
		}
		return errors.New("nats: connection closed")
	})
	forwarder := newRoleForwarderLimited(cfg, limit)
	cleanupRoleForwarder(t, forwarder)
	cfg.roleForwards = forwarder
	handler := coreNATSDeliveryHandler(cfg)
	items := make([]contracts.Envelope, limit+1)
	for i := range items {
		items[i] = listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("full-lane-%d", i))
		items[i].Payload = `{"type":"worker-queued"}`
	}
	for _, item := range items[:limit] {
		handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	}
	waitFor(t, fmt.Sprintf("the %d messages held", limit), func() bool {
		return len(linesIn(harness.logs.String(), roleHeldLine, nil)) >= limit
	})
	if full := linesIn(harness.logs.String(), roleLaneFullLine, nil); len(full) != 0 {
		t.Fatalf("the lane said it was full with a slot still free: %v", full)
	}
	fifth := make(chan struct{})
	go func() {
		defer close(fifth)
		handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, items[limit])})
	}()
	waitFor(t, "the lane to say its slots are full", func() bool {
		return len(linesIn(harness.logs.String(), roleLaneFullLine, nil)) == 1
	})

	up.Store(true)
	<-fifth
	forwarder.settled(t)

	logs := harness.logs.String()
	full := linesIn(logs, roleLaneFullLine, nil)
	room := linesIn(logs, roleLaneRoomLine, nil)
	if len(full) != 1 || full[0]["level"] != "ERROR" || full[0]["slots"] != float64(limit) {
		t.Fatalf("full lines %v, want one at ERROR naming %d slots:\n%s", full, limit, logs)
	}
	if len(room) != 1 || room[0]["level"] != "ERROR" {
		t.Fatalf("room lines %v, want one at ERROR:\n%s", room, logs)
	}
	for _, item := range items {
		if got := countLogged(logs, hourForwardLine, item.EventID); got != 1 {
			t.Fatalf("message %s was forwarded %d times, want once:\n%s", item.EventID, got, logs)
		}
	}
}

// No network work enters this bubble: it drives the slot transitions alone.
// synctest.Wait proves the releases completed or blocked while laneFull's clock read waits.
func fullLaneReportsFullBeforeRoom(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		logs := &cmdtest.LockedBuffer{}
		paused, resume := make(chan struct{}), make(chan struct{})
		var reads atomic.Int32
		at := time.Unix(1700000000, 0)
		cfg := listenerDeliveryHandlerConfig{
			logger: logging.NewWithWriter("test", logs),
			now: func() time.Time {
				if reads.Add(1) == 1 {
					close(paused)
					<-resume
					return at
				}
				return at.Add(time.Second)
			},
		}
		forwarder := newRoleForwarderLimited(cfg, 4)
		cleanupRoleForwarder(t, forwarder)
		t.Cleanup(func() {
			for len(forwarder.slots) > 0 {
				forwarder.release()
			}
		})
		for range 4 {
			if !forwarder.acquire() {
				t.Fatal("the unstopped lane refused an empty slot")
			}
		}
		fullDone, released := make(chan struct{}), make(chan struct{})
		resumeClock := sync.OnceFunc(func() { close(resume) })
		t.Cleanup(func() {
			resumeClock()
			testwait.Receive(t, "the full transition to join during cleanup", fullDone)
		})
		go func() {
			defer close(fullDone)
			forwarder.laneFull()
		}()
		testwait.Receive(t, "laneFull's clock read after it set the full flag", paused)
		go func() {
			defer close(released)
			forwarder.release()
			forwarder.release()
		}()
		t.Cleanup(func() {
			resumeClock()
			testwait.Receive(t, "the slot releases to join during cleanup", released)
		})
		synctest.Wait()
		if output := logs.String(); len(linesIn(output, roleLaneFullLine, nil)) != 0 || len(linesIn(output, roleLaneRoomLine, nil)) != 0 {
			t.Errorf("slots_released_during_the_full_clock_read: neither transition may log before the paused clock resumes:\n%s", output)
		}
		resumeClock()
		testwait.Receive(t, "the full transition's line", fullDone)
		testwait.Receive(t, "the releases and the room transition's line", released)
		forwarder.release()
		forwarder.release()
		output := logs.String()
		full := linesIn(output, roleLaneFullLine, nil)
		room := linesIn(output, roleLaneRoomLine, nil)
		if len(full) != 1 || len(room) != 1 || full[0]["level"] != "ERROR" || room[0]["level"] != "ERROR" {
			t.Fatalf("the full and room lines are %v and %v, want one ERROR pair", full, room)
		}
		if strings.Index(output, roleLaneFullLine) > strings.Index(output, roleLaneRoomLine) {
			t.Errorf("slots_released_during_the_full_clock_read: the lane logged room before full:\n%s", output)
		}
		if duration, ok := room[0]["full_for"].(float64); !ok || duration != float64(time.Second) {
			t.Errorf("the room line's full_for is %v, want the one second between the two clock readings", room[0]["full_for"])
		}
	})
}

func fullLaneImmediatelyReportsRoom(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		logs := &cmdtest.LockedBuffer{}
		cfg := listenerDeliveryHandlerConfig{logger: logging.NewWithWriter("test", logs), now: time.Now}
		f := newRoleForwarderLimited(cfg, 4)
		cleanupRoleForwarder(t, f)
		t.Cleanup(func() {
			for len(f.slots) > 0 {
				f.release()
			}
		})
		for range 4 {
			if !f.acquire() {
				t.Fatal("slots_freed_before_the_full_transition: reserve four slots")
			}
		}
		f.release()
		f.release()
		f.laneFull()
		output := logs.String()
		full, room := linesIn(output, roleLaneFullLine, nil), linesIn(output, roleLaneRoomLine, nil)
		if len(full) != 1 || len(room) != 1 || strings.Index(output, roleLaneFullLine) > strings.Index(output, roleLaneRoomLine) {
			t.Fatalf("slots_freed_before_the_full_transition: synchronous transition must report one full/room pair in order:\n%s", output)
		}
		f.release()
		f.release()
	})
}
