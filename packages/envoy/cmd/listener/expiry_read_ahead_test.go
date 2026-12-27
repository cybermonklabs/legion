package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func expiryReadAheadRig(t *testing.T, options ...session.KnownSessionsOption) (*expiryRig, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client := relayRigClient(t, proxy.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	relay := newRelayRigUnownedOn(t, client, proxy.URL(), relayPauseFirst, relayPauseMax)
	return expiryRigOn(t, relay, options...), proxy
}

func storeExpiryReadAheadMail(t *testing.T, rig *expiryRig, subjects []string) []uint64 {
	t.Helper()
	js := rig.harness.client.JS()
	futures := make([]natsgo.PubAckFuture, len(subjects))
	for i, subject := range subjects {
		body := marshalListenerEnvelope(t, listenerTestEnvelope(subject, fmt.Sprintf("expiry-read-ahead-%d", i)))
		future, err := js.PublishAsync(subject, body, natsgo.StallWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("store message %d on %s: %v", i, subject, err)
		}
		futures[i] = future
	}
	acks := burstAcks(t, js, "the read-ahead fixture's stored messages", futures)
	sequences := make([]uint64, len(acks))
	for i, ack := range acks {
		sequences[i] = ack.Sequence
	}
	return sequences
}

// Three production minutes hold 4,316 messages, and a read takes 10 ms there. A tenth of the messages at ten times the
// round trip leaves a cycle as many waits for each message, with a tenth of the work that a slow machine adds to them.
const (
	threeProductionMinutes = 432
	readRoundTrip          = 100 * time.Millisecond
)

func TestTheExpiryWalkPassesThreeProductionMinutesEachCycle(t *testing.T) {
	t.Parallel()
	const (
		coveredTopic   = "notifications.team.expiry-read-ahead-covered"
		unmatchedTopic = "notifications.team.expiry-read-ahead-unmatched"
		stoppedSession = "ses_expiry_read_ahead_stopped"
	)
	ctx := testwait.Context(t)
	rig, proxy := expiryReadAheadRig(t)
	var records storedRecords
	records.follows(stoppedSession, []string{coveredTopic}, time.Now())
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	if observed, err := rig.deps.known.Observe(ctx, untilGiveUp(t)); err != nil || !observed.CaughtUp {
		t.Fatalf("the known-session copy did not catch up: %+v, %v", observed, err)
	}
	oldest := rig.store(t, coveredTopic)
	start := time.Now().Add(walkedAge)
	if err := rig.relays.walkExpiry(ctx, start); err != nil {
		t.Fatalf("record the stopped session's oldest owed message: %v", err)
	}
	if owed := expirySequences(rig.readExpiry(t, stoppedSession).Owed); !slices.Equal(owed, []uint64{oldest}) {
		t.Fatalf("the stopped session is owed %v, want its oldest message %d", owed, oldest)
	}
	if observed, err := rig.deps.known.Observe(ctx, untilGiveUp(t)); err != nil || !observed.CaughtUp {
		t.Fatalf("the known-session copy did not receive the oldest owed message: %+v, %v", observed, err)
	}
	subjects := make([]string, threeProductionMinutes)
	for i := range subjects {
		subjects[i] = coveredTopic
		if i%2 != 0 {
			subjects[i] = unmatchedTopic
		}
	}
	for cycle := 1; cycle <= 2; cycle++ {
		messages := storeExpiryReadAheadMail(t, rig, subjects)
		before := rig.readPlace(t).Through
		proxy.SetLatency(readRoundTrip)
		began := time.Now()
		walkErr := rig.relays.walkExpiry(ctx, start.Add(time.Duration(cycle)*presenceInterval))
		took := time.Since(began)
		proxy.SetLatency(0)
		place := rig.readPlace(t).Through
		passed := 0
		for _, sequence := range messages {
			if sequence <= place {
				passed++
			}
		}
		t.Logf("cycle %d with %s read round trips took %s, passed %d stored messages and moved from %d to %d: %v", cycle, readRoundTrip, took, passed, before, place, walkErr)
		if passed < threeProductionMinutes {
			t.Fatalf("cycle %d passed %d stored messages with %s read round trips, want at least %d (three production minutes); checkpoint %d, last message %d, walk error %v", cycle, passed, readRoundTrip, threeProductionMinutes, place, messages[len(messages)-1], walkErr)
		}
		if walkErr != nil {
			t.Fatalf("cycle %d: %v", cycle, walkErr)
		}
		if owed := expirySequences(rig.readExpiry(t, stoppedSession).Owed); !slices.Equal(owed, []uint64{oldest}) {
			t.Fatalf("cycle %d replaced the stopped session's oldest owed message %d with %v", cycle, oldest, owed)
		}
	}
}

func TestTheExpiryWalkPassesThreeProductionMinutesOfMailItsSessionsHaveRead(t *testing.T) {
	t.Parallel()
	const (
		readers = 3 * expiryWalkReadAhead
		topic   = "notifications.team.expiry-read-ahead-read"
	)
	ctx := testwait.Context(t)
	rig, proxy := expiryReadAheadRig(t)
	reader := func(i int) string { return fmt.Sprintf("ses_expiry_read_ahead_reader_%03d", i) }
	var records storedRecords
	for i := range readers {
		records.follows(reader(i), []string{topic}, time.Now())
	}
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	messages := storeExpiryReadAheadMail(t, rig, slices.Repeat([]string{topic}, threeProductionMinutes))
	last := messages[len(messages)-1]
	resume := mustJSON(t, bus.SessionResumeRecord{Floor: last, StreamID: rig.streamID(t)})
	for i := range readers {
		rig.storeRaw(t, bus.SessionResumeSubject(reader(i)), resume)
	}
	if observed, err := rig.deps.known.Observe(ctx, untilGiveUp(t)); err != nil || !observed.CaughtUp {
		t.Fatalf("the known-session copy did not catch up: %+v, %v", observed, err)
	}
	proxy.SetLatency(readRoundTrip)
	began := time.Now()
	walkErr := rig.relays.walkExpiry(ctx, time.Now().Add(walkedAge))
	took := time.Since(began)
	proxy.SetLatency(0)
	place := rig.readPlace(t).Through
	t.Logf("with %s round trips and %d sessions that had read each message, one cycle took %s and stood at %d of %d: %v", readRoundTrip, readers, took, place, last, walkErr)
	if walkErr != nil || place < last {
		t.Fatalf("one cycle stood at %d (%v), want it past the last of the %d messages at %d", place, walkErr, threeProductionMinutes, last)
	}
	for i := range readers {
		if record, held := rig.deps.known.Get(reader(i)); !held || record.Expiry != nil {
			t.Fatalf("the walk recorded %+v for %s, which had read every message", record.Expiry, reader(i))
		}
	}
}

func TestTheExpiryWalkPassesStoredMessagesBeyondDeletedSequences(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, _ := expiryReadAheadRig(t)
	const deleted = "notifications.team.expiry-read-ahead-deleted"
	sessions := []string{"ses_expiry_before_hole", "ses_expiry_inside_hole", "ses_expiry_after_hole"}
	var records storedRecords
	for _, sessionID := range sessions {
		records.follows(sessionID, nil, time.Now())
	}
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	subjects := make([]string, 134)
	for i := range subjects {
		subjects[i] = deleted
	}
	for i, position := range []int{0, 2, 132} {
		subjects[position] = contracts.LegacyAgentSubject(sessions[i])
	}
	messages := storeExpiryReadAheadMail(t, rig, subjects)
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: deleted}); err != nil {
		t.Fatalf("delete the messages inside and beyond one read-ahead window: %v", err)
	}
	if err := rig.relays.walkExpiry(ctx, time.Now().Add(walkedAge)); err != nil {
		t.Fatalf("walk across the deleted sequences: %v", err)
	}
	if place := rig.readPlace(t); place.Through != messages[133] || place.KnownFrom != 1 {
		t.Fatalf("the walk stands at %+v, want it past the deleted sequence %d, the stream's last, with nothing left unseen", place, messages[133])
	}
	for i, position := range []int{0, 2, 132} {
		if owed := expirySequences(rig.readExpiry(t, sessions[i]).Owed); !slices.Equal(owed, []uint64{messages[position]}) {
			t.Errorf("the walk passed the message at %d with %v owed to %s", messages[position], owed, sessions[i])
		}
	}
}

func TestTheExpiryWalkStopsBeforeAnUnansweredReadWhoseSuccessorAnswered(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, proxy := expiryReadAheadRig(t)
	fake := clocktest.New(time.Now())
	rig.relays.clock = fake
	sessions := []string{"ses_expiry_read_one", "ses_expiry_read_two", "ses_expiry_read_three"}
	var records storedRecords
	subjects := make([]string, len(sessions))
	for i, sessionID := range sessions {
		records.follows(sessionID, nil, time.Now())
		subjects[i] = contracts.LegacyAgentSubject(sessionID)
	}
	fillBuckets(t, testnats.Connect(t, rig.url), records)
	messages := storeExpiryReadAheadMail(t, rig, subjects)
	const get = "$JS.API.STREAM.MSG.GET." + bus.Stream
	held := proxy.Withhold(get, fmt.Sprintf(`"seq":%d,`, messages[1]))
	t.Cleanup(held.Release)
	later := proxy.Withhold(get, fmt.Sprintf(`"seq":%d,`, messages[2]))
	t.Cleanup(later.Release)
	wire := watchCauseWire(t, rig.url, get, "_INBOX.>")
	walkCtx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	now := time.Now().Add(walkedAge)
	go func() { ended <- rig.relays.walkExpiry(walkCtx, now) }()
	testwait.Receive(t, "the second stored-message request to be held", held.Held())
	if _, concurrent := testwait.Within(later.Held(), expiryWalkBudget/2); !concurrent {
		t.Fatal("the second stored-message read is held and no third read began, want bounded read-ahead before the second answers")
	}
	later.Release()
	for {
		msg := testwait.Receive(t, "the third stored-message answer while the second request is still held", wire.messages)
		if msg.Subject == get {
			continue
		}
		var answer struct {
			Message struct {
				Sequence uint64 `json:"seq"`
				Subject  string `json:"subject"`
			} `json:"message"`
		}
		if json.Unmarshal(msg.Data, &answer) != nil || answer.Message.Sequence != messages[2] || answer.Message.Subject != subjects[2] {
			continue
		}
		break
	}
	fake.Advance(expiryWalkBudget / 4 * 3)
	if err := testwait.Receive(t, "the walk to return at its stored-read deadline", ended); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the held read answered %v, want context.DeadlineExceeded", err)
	}
	if place := rig.readPlace(t); place.Through != messages[0] {
		t.Fatalf("a later read answered before the failed read at %d, and the walk saved %d, want %d", messages[1], place.Through, messages[0])
	}
	if owed := expirySequences(rig.readExpiry(t, sessions[0]).Owed); !slices.Equal(owed, []uint64{messages[0]}) {
		t.Fatalf("before the failed read %s is owed %v, want %d", sessions[0], owed, messages[0])
	}
	for _, sessionID := range sessions[1:] {
		record, found, err := rig.deps.known.Read(ctx, sessionID)
		if err != nil || !found {
			t.Fatalf("read %s after the failed read: found %t, %v", sessionID, found, err)
		}
		if record.Expiry != nil && len(record.Expiry.Owed) != 0 {
			t.Errorf("the walk recorded %v for %s beyond the failed read", expirySequences(record.Expiry.Owed), sessionID)
		}
	}
	held.Release()
	if err := rig.relays.walkExpiry(ctx, now.Add(presenceInterval)); err != nil {
		t.Fatalf("resume at the failed read: %v", err)
	}
	if place := rig.readPlace(t); place.Through != messages[2] {
		t.Fatalf("the next cycle saved %d, want the last stored message %d", place.Through, messages[2])
	}
	for i, sessionID := range sessions {
		if owed := expirySequences(rig.readExpiry(t, sessionID).Owed); !slices.Equal(owed, []uint64{messages[i]}) {
			t.Errorf("after the retry %s is owed %v, want %d", sessionID, owed, messages[i])
		}
	}
}

func expiryWideRig(t *testing.T) (*expiryRig, *testnats.Proxy) {
	t.Helper()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, proxy.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	rig := expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax))
	rig.deps.clock, rig.relays.clock, rig.deps.consumers.clock = clock.Real(), clock.Real(), clock.Real()
	return rig, proxy
}

func expiryWideTopics(count int) []string {
	topics := make([]string, count)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.expiry-wide-%04d", i)
	}
	return topics
}

func TestASessionWithManyTopicsHoldsTheWalkForNoOther(t *testing.T) {
	t.Parallel()
	const wide, other, otherTopic = "ses_expiry_wide", "ses_expiry_beside_wide", "notifications.team.expiry-beside-wide"
	for _, row := range []struct {
		topics    int
		roundTrip time.Duration
	}{{5, 10 * time.Millisecond}, {682, 10 * time.Millisecond}, {2015, 2 * time.Millisecond}} {
		t.Run(fmt.Sprintf("%d topics at %s", row.topics, row.roundTrip), func(t *testing.T) {
			ctx := testwait.Context(t)
			rig, proxy := expiryWideRig(t)
			rig.join(t, other, otherTopic)
			rig.leave(t)
			topics := expiryWideTopics(row.topics)
			rig.join(t, wide, topics...)
			first := rig.store(t, topics[0])
			start := time.Now().Add(walkedAge)
			if err := rig.relays.walkExpiry(ctx, start); err != nil {
				t.Fatalf("the walk past the first message: %v", err)
			}
			rig.requireOwed(t, "before it reads", first)
			rig.storeBeside(t)
			proxy.SetLatency(row.roundTrip)
			standIn := rig.attach(t, answerDone)
			rig.finish(t, standIn)
			standIn.close()
			rig.leave(t)
			proxy.SetLatency(0)
			next, lost := rig.store(t, topics[1]), rig.store(t, otherTopic)
			proxy.SetLatency(row.roundTrip)
			err := rig.relays.walkExpiry(ctx, start.Add(presenceInterval))
			proxy.SetLatency(0)
			if place := rig.readPlace(t).Through; err != nil || place < lost {
				t.Fatalf("the cycle after a session with %d topics read its owed message and stopped stands at %d (%v), want it past the next message for that session at %d and the one for another session at %d",
					row.topics, place, err, next, lost)
			}
			rig.requireOwed(t, "after the cycle", next)
			rig.ageOut(t, lost)
			rig.sessionID = other
			rig.requireLoss(t, "at the other session's return, with no resume point", expiryReturn{topics: []string{otherTopic}}, lost)
		})
	}
}

func TestASessionWithManyTopicsIsToldOfItsLossAtItsFirstRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		topics    int
		roundTrip time.Duration
	}{{5, 10 * time.Millisecond}, {64, 10 * time.Millisecond}, {682, 2 * time.Millisecond}} {
		t.Run(fmt.Sprintf("%d topics at %s", row.topics, row.roundTrip), func(t *testing.T) {
			rig, proxy := expiryWideRig(t)
			topics := expiryWideTopics(row.topics)
			rig.join(t, "ses_expiry_wide", topics...)
			rig.leave(t)
			lost := rig.store(t, topics[0])
			if err := rig.relays.walkExpiry(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
				t.Fatalf("the walk past the message: %v", err)
			}
			rig.ageOut(t, lost)
			rig.storeBeside(t)
			proxy.SetLatency(row.roundTrip)
			rig.requireLoss(t, "at the first registration after the loss", expiryReturn{topics: topics, resume: &rig.resume}, lost)
			proxy.SetLatency(0)
		})
	}
}
