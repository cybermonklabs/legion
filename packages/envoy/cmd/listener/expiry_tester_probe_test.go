package main

import (
	"os"
	"slices"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testerFrame is the independent tester's probe: at a frame that does not come it says what the consumer
// holds, makes the one event that TESTER_EVENT names, and says whether the message came after it.
func (s *randomSchedule) testerFrame(listener *randomListener, host *randomHost, standIn *sessionStandIn, mail *randomMail) relayedFrame {
	s.t.Helper()
	take := func(within time.Duration) (relayedFrame, bool) {
		select {
		case frame := <-standIn.frames:
			return frame, true
		case <-time.After(within):
			return relayedFrame{}, false
		}
	}
	if frame, ok := take(8 * time.Second); ok {
		return frame
	}
	event := os.Getenv("TESTER_EVENT")
	at := slices.Index(s.listeners, listener)
	state := func(when string) {
		info, err := listener.rig.consumers.Info(testwait.Context(s.t), host.id)
		if err != nil {
			s.t.Logf("TESTER %s: the consumer of %s: %v", when, host.id, err)
			return
		}
		first, last := s.stream()
		_, getErr := s.js.GetMsg(bus.Stream, mail.sequence)
		s.t.Logf("TESTER %s: %s misses %d (project %q); stream %d to %d, the message is stored: %t; consumer: delivered %d, ack floor %d, ack pending %d, redelivered %d, pending %d, waiting pulls %d, start %d, filters %v, created %s, now %s, last delivery %v",
			when, host.id, mail.sequence, mail.project, first, last, getErr == nil, info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, info.NumRedelivered, info.NumPending, info.NumWaiting,
			info.Config.OptStartSeq, info.Config.FilterSubjects, info.Created.Format(time.StampMilli), time.Now().UTC().Format(time.StampMilli), info.Delivered.Last)
	}
	state("before the event")
	lines := strings.Split(listener.rig.harness.logs.String(), "\n")
	for _, line := range lines[max(0, len(lines)-400):] {
		if strings.Contains(line, host.id) && !strings.Contains(line, "registration accepted") {
			s.t.Logf("TESTERLOG %s", line)
		}
	}
	idle := func(of *randomListener) {
		of.rig.relays.setOwned(false)
		testwait.Eventually(s.t, "the listener's relays to end", func() bool {
			of.rig.relays.runs.mu.Lock()
			defer of.rig.relays.runs.mu.Unlock()
			return of.rig.relays.runs.n == 0
		})
	}
	switch event {
	case "wait":
	case "clock":
		listener.clock.Advance(31 * time.Second)
	case "register":
		listener.rig.sessionID = host.id
		listener.rig.comeBack(s.t, expiryReturn{topics: host.topics, resume: &host.resume, confirms: true})
	case "message":
		subject := contracts.LegacyAgentSubject(host.id)
		ack, err := s.js.Publish(subject, marshalListenerEnvelope(s.t, listenerTestEnvelope(subject, "tester-next")), natsgo.Context(testwait.Context(s.t)))
		if err != nil {
			s.t.Fatal(err)
		}
		s.t.Logf("TESTER stored %d", ack.Sequence)
	case "restart":
		idle(listener)
		listener.rig.relays.setOwned(true)
	case "other":
		idle(listener)
		s.listeners[1-at].rig.relays.setOwned(true)
	default:
		s.t.Fatalf("TESTER no event %q", event)
	}
	began, came, seen := time.Now(), false, []uint64{}
	for !came && time.Since(began) < 40*time.Second {
		if frame, ok := take(time.Second); ok {
			seen = append(seen, frame.seq)
			came = frame.seq == mail.sequence
		}
	}
	state("after the event")
	s.t.Fatalf("TESTER RESULT %s event %s at listener %d: message %d came: %t after %s, frames %v", s.t.Name(), event, at, mail.sequence, came, time.Since(began).Round(time.Millisecond), seen)
	return relayedFrame{}
}
