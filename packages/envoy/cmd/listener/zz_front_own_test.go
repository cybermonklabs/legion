//go:build testhooks

package main

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func zzFrontAway(t *testing.T) (*expiryRig, *sessionStandIn, uint64) {
	t.Helper()
	url := expiryURL(t)
	clock := &stateClock{}
	relay := newRelayRigUnownedOnAs(t, relayRigClient(t, url, bus.WithKeepInterval(backgroundReadsHeld)), url, relayPauseFirst, relayPauseMax, nil,
		session.WithSessionTTL(2*session.GoneHorizon), session.WithSessionClock(clock.Now))
	rig := expiryRigOn(t, relay)
	rig.join(t, "ses_front_own")
	standIn := rig.attach(t, answerDone)
	var wrote uint64
	for range 2 {
		wrote = rig.store(t, rig.inbox())
		if got := rig.finish(t, standIn); got != wrote {
			t.Fatalf("UNKNOWN: the session finished %d, want %d", got, wrote)
		}
	}
	clock.advance(3 * session.GoneHorizon)
	rig.harness.sessions.PruneLapsed()
	testwait.Eventually(t, "the relay to end as the entry lapses", func() bool {
		rig.relays.framesMu.Lock()
		defer rig.relays.framesMu.Unlock()
		for record := range rig.relays.records {
			if record.sessionID == rig.sessionID && !record.ending && !record.ended {
				return false
			}
		}
		return true
	})
	clock.advance(-3 * session.GoneHorizon)
	if _, err := rig.consumers.Info(testwait.Context(t), rig.sessionID); err != nil {
		t.Fatalf("UNKNOWN: the consumer does not stand: %v", err)
	}
	rig.store(t, rig.inbox())
	through := rig.storeBeside(t)
	rig.storeBeside(t)
	info, err := rig.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	for seq := info.State.FirstSeq; seq <= through; seq++ {
		_ = rig.harness.client.JS().DeleteMsg(bus.Stream, seq)
	}
	return rig, standIn, wrote
}

func zzFrameKey(frame relayedFrame) string {
	if frame.msg.Header.Get(bus.RelayHeaderGap) != "true" {
		return "none"
	}
	return frame.msg.Header.Get(bus.RelayHeaderGapStreamID) + "/" + frame.msg.Header.Get(bus.RelayHeaderGapStreamSeq)
}

func zzAnswerKey(answer expiryAnswer) string {
	if !answer.gap {
		return "none"
	}
	if answer.key == nil {
		return "no key"
	}
	return fmt.Sprintf("%s/%d", answer.key.StreamID, answer.key.Sequence)
}

func TestZZAFrontGapThatARegistrationFoundItselfHasOneKey(t *testing.T) {
	for _, order := range []string{"report and frame before the answer", "report before the answer, frame after it", "natural, mail waits", "natural, mail after the answer"} {
		t.Run(order, func(t *testing.T) {
			rig, standIn, wrote := zzFrontAway(t)
			body := rig.registration(t, expiryReturn{confirms: true, resume: &wrote})
			front := session.FrontKeyStream(rig.streamID(t))
			var frame relayedFrame
			var answer expiryAnswer
			switch order {
			case "natural, mail waits":
				rig.store(t, rig.inbox())
				answer = expiryAnswerOf(t, rig.send(t, body))
				frame = standIn.receive(t, 1)[0]
			case "natural, mail after the answer":
				answer = expiryAnswerOf(t, rig.send(t, body))
				rig.awaitStartJudged(t)
				rig.store(t, rig.inbox())
				frame = standIn.receive(t, 1)[0]
			default:
				held, release := make(chan struct{}), make(chan struct{})
				let := sync.OnceFunc(func() { close(release) })
				t.Cleanup(let)
				rig.deps.consumers.beforeAnswer = sync.OnceFunc(func() {
					close(held)
					<-release
				})
				answers := make(chan *httptest.ResponseRecorder, 1)
				go func() { answers <- rig.send(t, body) }()
				testwait.Receive(t, "the registration to be held before it writes the record", held)
				testwait.Eventually(t, "the relay's front report to land in the record", func() bool {
					record, found, err := rig.deps.known.Read(testwait.Context(t), rig.sessionID)
					return err == nil && found && record.Expiry != nil && slices.ContainsFunc(record.Expiry.Reports, func(report session.ExpiryReport) bool {
						return report.Key.StreamID == front
					})
				})
				if order == "report and frame before the answer" {
					rig.store(t, rig.inbox())
					frame = standIn.receive(t, 1)[0]
				}
				let()
				answer = expiryAnswerOf(t, testwait.Receive(t, "the registration's answer", answers))
				if order != "report and frame before the answer" {
					rig.store(t, rig.inbox())
					frame = standIn.receive(t, 1)[0]
				}
			}
			rig.store(t, rig.inbox())
			next := standIn.receive(t, 1)[0]
			told := map[string]bool{}
			for _, key := range []string{zzAnswerKey(answer), zzFrameKey(frame), zzFrameKey(next)} {
				if key != "none" {
					told[key] = true
				}
			}
			record, _, _ := rig.deps.known.Read(testwait.Context(t), rig.sessionID)
			t.Logf("ZZ %s | keys %d | answer %s | frame %s | next frame %s | reports %+v", order, len(told), zzAnswerKey(answer), zzFrameKey(frame), zzFrameKey(next), record.Expiry.Reports)
			if len(told) != 1 {
				t.Errorf("one gap of the front has %d keys, so a host shows it %d times", len(told), len(told))
			}
		})
	}
}
