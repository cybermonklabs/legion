//go:build testhooks

package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func removeConsumerAsTheServerDoes(t *testing.T, rig *sessionConsumerRig, sessionID string) {
	t.Helper()
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, sessionID)); err != nil {
		t.Fatalf("remove the consumer of %s: %v", sessionID, err)
	}
	rig.awaitNoConsumer(t, sessionID)
}

func TestASessionBackBeforeItsRowIsReapedIsShownWhatItMissed(t *testing.T) {
	t.Parallel()
	const topic, sessionID = "notifications.team.return", "ses_return_before_reap"
	for _, row := range []struct {
		name                                     string
		walked, own, reaped, placed, undecodable bool
	}{
		{name: "the walk had read the post", walked: true, own: true},
		{name: "the walk had not read the post", own: true},
		{name: "no message of its own is stored", walked: true},
		{name: "its row cannot be decoded", own: true, undecodable: true},
		{name: "the reaper had stopped its row", walked: true, own: true, reaped: true},
		{name: "it brings its place", walked: true, own: true, placed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := expiryRigOn(t, expiryRelay(t))
			before.join(t, sessionID, topic)
			js := before.harness.client.JS()
			awaitSessionConsumerStored(t, before.harness.client.Conn, sessionID)
			post := before.store(t, topic)
			if row.walked {
				before.pass(t, walkedAge)
			}
			if row.reaped {
				before.leave(t)
				reapFollowedSession(t, before.sessionConsumerRig, sessionID)
				if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: bus.SessionResumeSubject(sessionID)}); err != nil {
					t.Fatalf("remove the session's resume record: %v", err)
				}
			} else {
				removeConsumerAsTheServerDoes(t, before.sessionConsumerRig, sessionID)
			}
			if row.undecodable {
				if _, err := interestBucket(t, before.sessionConsumerRig).Put(sessionID, []byte("{")); err != nil {
					t.Fatalf("damage the session's row: %v", err)
				}
			}
			if row.own {
				before.store(t, before.inbox())
			}

			client := relayRigClient(t, before.url, bus.WithKeepInterval(backgroundReadsHeld))
			after := expiryRigOn(t, newRelayRigUnownedOn(t, client, before.url, relayPauseFirst, relayPauseMax))
			after.sessionID = sessionID
			back := expiryReturn{epoch: "epoch-2", topics: []string{topic}, confirms: true}
			if row.placed {
				back.resume = &before.resume
			}
			returned := after.comeBack(t, back)
			if returned.gap {
				t.Errorf("the return tells a gap, want none, since the stream still holds the post: %s", returned.raw)
			}
			marker := after.store(t, topic)
			standIn := after.attach(t, answerDone)
			shown := map[uint64]bool{}
			for !shown[marker] {
				frame := standIn.receive(t, 1)[0]
				shown[frame.seq] = true
				if frame.msg.Header.Get(bus.RelayHeaderGap) != "" {
					t.Errorf("the frame of %d tells a gap, want none, since the stream still holds the post", frame.seq)
				}
			}
			if !shown[post] {
				t.Fatalf("the session came back at %d and was shown %v, want it shown the post at %d, stored on its topic while it was away", returned.start, shown, post)
			}
			awaitAcked(t, after.consumers, sessionID, marker)

			after.ageOut(t, post)
			after.pass(t, walkedAge)
			back.resume = &marker
			after.requireNoLoss(t, "after the post that the session was shown expired", back)
		})
	}
}

func TestAFreshModeSessionWithAStoredRowAndNoPlaceStartsAtTheStreamsFirstMessage(t *testing.T) {
	t.Parallel()
	const topic, sessionID = "notifications.team.return", "ses_return_fresh"
	fields := map[string]any{"topics": []string{topic}}
	before := newSessionConsumerRig(t)
	before.register(t, sessionID, fields)
	removeConsumerAsTheServerDoes(t, before, sessionID)
	post := before.store(t, topic)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), before.harness.client.Conn, bus.ConnRequester{Conn: before.harness.client.Conn}, 1,
		consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: post + 1}); err != nil {
		t.Fatalf("create the selection bucket at the cutover: %v", err)
	}

	url := testnats.URL(t)
	fresh := bus.WithConsumerNames(consumernames.ModeFresh)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), fresh)
	if err != nil {
		t.Fatalf("connect the listener in the fresh mode: %v", err)
	}
	t.Cleanup(client.Close)
	after := newSessionConsumerRigWithConnections(t, client, url, url, []bus.ConnectOption{fresh}, nil)
	after.register(t, sessionID, fields)
	if start := after.startSeq(t, sessionID); start != post {
		t.Fatalf("the consumer of %s starts at %d, want %d, the stream's first message, stored on its topic while it was away", sessionID, start, post)
	}
}

func TestASessionWithNoStoredRowStartsAtItsOwnFirstMessage(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.return"
	for _, row := range []struct {
		name, sessionID string
		removed         bool
	}{
		{"it never registered", "ses_return_never_registered", false},
		{"its row was removed", "ses_return_row_removed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			fields := map[string]any{"topics": []string{topic}}
			if row.removed {
				rig.register(t, row.sessionID, fields)
				removeConsumerAsTheServerDoes(t, rig, row.sessionID)
				if err := interestBucket(t, rig).Delete(row.sessionID); err != nil {
					t.Fatalf("remove the row of %s: %v", row.sessionID, err)
				}
				testwait.Eventually(t, "the listener to see the row of "+row.sessionID+" removed", func() bool {
					_, cached := rig.harness.registry.Cached(row.sessionID)
					return !cached
				})
			}
			post := rig.store(t, topic)
			own := rig.store(t, contracts.LegacyAgentSubject(row.sessionID))
			rig.register(t, row.sessionID, fields)
			if start := rig.startSeq(t, row.sessionID); start != own {
				t.Fatalf("the consumer of %s starts at %d, want %d, its own first message, and not %d, a post from before it followed the topic", row.sessionID, start, own, post)
			}
		})
	}
}
