package main

import (
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type testerListener struct {
	*relayRig
	walk   func(t *testing.T)
	settle func(t *testing.T)
	record func(t *testing.T, sessionID string) string
}

// testerWalks gives a listener its expiry walk; it stays nil where the commit has none.
var testerWalks func(t *testing.T, listener *testerListener)

func testerListenerOn(t *testing.T, rig *relayRig) *testerListener {
	t.Helper()
	listener := &testerListener{relayRig: rig, walk: func(*testing.T) {}, settle: func(*testing.T) {},
		record: func(*testing.T, string) string { return "no expiry record at this commit" }}
	if testerWalks != nil {
		testerWalks(t, listener)
	}
	return listener
}

func (l *testerListener) put(t *testing.T, subject, key string) uint64 {
	t.Helper()
	ack, err := l.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, key)))
	if err != nil {
		t.Fatalf("store %s: %v", key, err)
	}
	return ack.Sequence
}

func (l *testerListener) register(t *testing.T, sessionID, epoch, topic string, resume *uint64) (start uint64, gap bool) {
	t.Helper()
	delivery := map[string]any{"consumer": true, "epoch": epoch}
	if testerWalks != nil {
		delivery["confirms_gap"] = true
	}
	if resume != nil {
		delivery["resume"] = map[string]any{"stream_id": l.streamID(t), "seq": *resume}
	}
	l.settle(t)
	answer := l.subscribe(t, string(mustJSON(t, map[string]any{
		"session_id": sessionID, "self_subscribed": true, "topics": []string{topic}, "delivery": delivery,
	})))
	l.settle(t)
	return answer.Delivery.ConsumerStart, answer.Delivery.Gap != nil && *answer.Delivery.Gap
}

func (l *testerListener) relaysEnd(t *testing.T) {
	t.Helper()
	l.relays.setOwned(false)
	testwait.Eventually(t, "the listener's relays to end", func() bool {
		l.relays.runs.mu.Lock()
		defer l.relays.runs.mu.Unlock()
		return l.relays.runs.n == 0
	})
}

func (l *testerListener) firstSequence(t *testing.T) uint64 {
	t.Helper()
	info, err := l.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.FirstSeq
}

// A session stops, a post on its topic is stored, and it comes back to a listener that never knew it. In production
// the server removes the consumer while no listener runs, so nobody saved a place.
func TestTesterAReturnBeforeTheReapersMark(t *testing.T) {
	t.Parallel()
	const topic, sessionID = "notifications.team.tester", "ses_tester_skip"
	for _, row := range []struct {
		name                              string
		walkedBefore, own, marked, placed bool
	}{
		{"no mark, no place; the walk read the post before the return", true, true, false, false},
		{"no mark, no place; the walk had not read the post", false, true, false, false},
		{"no mark, no place, and no message of its own", true, false, false, false},
		{"CONTROL the reaper marked the row", true, true, true, false},
		{"CONTROL the session brings its saved place", true, true, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := testerListenerOn(t, newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, bus.WithKeepInterval(backgroundReadsHeld)))
			start, _ := before.register(t, sessionID, "epoch-1", topic, nil)
			place := start - 1
			awaitSessionConsumerStored(t, testnats.Connect(t, before.url), sessionID)
			post := before.put(t, topic, "the post")
			if row.walkedBefore {
				before.walk(t)
			}
			if row.marked {
				before.deregister(t, sessionID, "")
				reapFollowedSession(t, before.sessionConsumerRig, sessionID)
			} else if err := before.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, sessionID)); err != nil {
				t.Fatalf("remove the consumer as the server does: %v", err)
			}
			before.awaitNoConsumer(t, sessionID)
			if err := before.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: bus.SessionResumeSubject(sessionID)}); err != nil {
				t.Fatal(err)
			}
			inbox := contracts.LegacyAgentSubject(sessionID)
			var own uint64
			if row.own {
				own = before.put(t, inbox, "the session's own message")
			}

			after := testerListenerOn(t, newRelayRigUnownedOn(t, relayRigClient(t, before.url, bus.WithKeepInterval(backgroundReadsHeld)), before.url, relayPauseFirst, relayPauseMax))
			var resume *uint64
			if row.placed {
				resume = &place
			}
			first := after.firstSequence(t)
			start, gapAtReturn := after.register(t, sessionID, "epoch-2", topic, resume)
			second := after.put(t, topic, "the second post")

			// run relays to the session until it was shown last.
			var gapFrames []uint64
			run := func(last uint64) (shown []uint64) {
				standIn := startSessionStandIn(t, after.url, sessionID, answerDone)
				after.relays.setOwned(true)
				for !slices.Contains(shown, last) {
					frame := standIn.receive(t, 1)[0]
					shown = append(shown, frame.seq)
					if frame.msg.Header.Get(bus.RelayHeaderGap) == "true" {
						gapFrames = append(gapFrames, frame.seq)
					}
				}
				awaitAcked(t, after.consumers, sessionID, last)
				after.relaysEnd(t)
				standIn.close()
				return shown
			}
			shown := run(second)
			t.Logf("RESULT %s | the return: stream's first %d, post %d, own message %d, consumer start %d, gap told %t | second post %d | shown %v, gap on frames %v", row.name, first, post, own, start, gapAtReturn, second, shown, gapFrames)
			after.walk(t)
			t.Logf("RESULT %s | record before the expiry: %s", row.name, after.record(t, sessionID))

			after.settle(t)
			if err := after.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: post + 1}); err != nil {
				t.Fatal(err)
			}
			after.walk(t)
			_, gapAtRegistration := after.register(t, sessionID, "epoch-2", topic, &second)
			gapFrames = nil
			third := after.put(t, topic, "the third post")
			shownLater := run(third)
			_, gapAtLast := after.register(t, sessionID, "epoch-2", topic, &third)
			t.Logf("RESULT %s | after post %d expired (stream's first %d): registration tells a gap %t; relay start shows %v, gap on frames %v; last registration tells a gap %t", row.name, post, after.firstSequence(t), gapAtRegistration, shownLater, gapFrames, gapAtLast)
			t.Logf("RESULT %s | record at the end: %s", row.name, after.record(t, sessionID))
			wasShown, wasTold := slices.Contains(shown, post), gapAtReturn || gapAtRegistration || gapAtLast || len(gapFrames) > 0
			t.Logf("RESULT %s | VERDICT post shown %t, session told %t", row.name, wasShown, wasTold)
			if !wasShown && !wasTold {
				t.Errorf("the post %d was neither shown nor told as lost", post)
			}
		})
	}
}
