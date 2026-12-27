package main

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *expiryRig) writePlace(t *testing.T, change func(walk *session.ExpiryWalk)) {
	t.Helper()
	ctx := testwait.Context(t)
	walk, revision, found, err := r.deps.known.ReadExpiryWalk(ctx)
	if err != nil || !found {
		t.Fatalf("read the walk's place: found %t, %v", found, err)
	}
	change(&walk)
	if _, stored, err := r.deps.known.WriteExpiryWalk(ctx, walk, revision); err != nil || !stored {
		t.Fatalf("write the walk's place %+v: stored %t, %v", walk, stored, err)
	}
}

func requireFrameGapNamed(t *testing.T, frame relayedFrame, want *lossKey) {
	t.Helper()
	if want != nil {
		requireFrameLoss(t, frame, *want)
		return
	}
	for _, header := range []string{bus.RelayHeaderGap, bus.RelayHeaderGapStreamID, bus.RelayHeaderGapStreamSeq} {
		if value := frame.msg.Header.Get(header); value != "" {
			t.Fatalf("the frame of stream sequence %d carries %s %q, want no gap", frame.seq, header, value)
		}
	}
}

func TestMailThatExpiredBeforeTheFirstWalkIsTold(t *testing.T) {
	t.Parallel()
	for _, walked := range []bool{false, true} {
		t.Run(fmt.Sprintf("walked=%t", walked), func(t *testing.T) {
			t.Parallel()
			rig := unwalkedExpiryRigOn(t, expiryRelay(t))
			rig.join(t, expirySession)
			rig.leave(t)
			lost := rig.store(t, rig.inbox())
			rig.ageOut(t, lost)
			if walked {
				rig.pass(t, 0)
			}
			if answer := rig.comeBack(t, expiryReturn{resume: &rig.resume}); !answer.gap {
				t.Errorf("the session lost the message at %d and is told nothing: %s", lost, answer.raw)
			}
		})
	}
}

func TestAWalkThatFallsBehindTheFrontWarnsNoSessionThatLostNothing(t *testing.T) {
	t.Parallel()
	const (
		live       = "ses_expiry_lost_nothing"
		topics     = 4
		recipients = 2 * int(expiryWalkBudget/2/recordCostBehind)
	)
	ctx := testwait.Context(t)
	fake := clocktest.New(time.Now())
	probe := &bucketWriteProbe{}
	relay := expiryRelay(t)
	relay.relays.clock = fake
	rig := expiryRigOn(t, relay, session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, live)
	topic := func(i int) string { return fmt.Sprintf("notifications.team.expiry-behind-%d", i) }
	var stopped storedRecords
	for i := range topics {
		for recipient := range recipients {
			stopped.follows(fmt.Sprintf("ses_expiry_behind_%d_%02d", i, recipient), []string{topic(i)}, time.Now())
		}
	}
	fillBuckets(t, testnats.Connect(t, rig.url), stopped)
	var messages []uint64
	for i := range topics {
		messages = append(messages, rig.store(t, topic(i)))
	}
	probe.after = func(observedBucketWrite) { fake.Advance(recordCostBehind) }
	behind := 0
	for cycle, message := range messages {
		budget, cancel := fake.WithTimeout(ctx, expiryWalkBudget)
		err := rig.relays.walkExpiry(budget, time.Now().Add(walkedAge+time.Duration(cycle)*presenceInterval))
		cancel()
		place := rig.readPlace(t)
		t.Logf("cycle %d left the place at %+v (%v)", cycle+1, place, err)
		if place.Through < message {
			behind++
		}
		rig.requireGaps(t, fmt.Sprintf("a session that lost nothing, after cycle %d", cycle+1), expiryReturn{}, false, false)
		rig.ageOut(t, message)
	}
	if behind < 2 {
		t.Fatalf("UNKNOWN: the walk was behind the front after %d of %d cycles, want at least 2", behind, topics)
	}
}

const recordCostBehind = 2 * time.Second

func TestAMessageThatLeavesTheFrontInsideACycleIsTold(t *testing.T) {
	t.Parallel()
	const topic, other = "notifications.team.expiry-front-first", "ses_expiry_front_other"
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	var stopped storedRecords
	stopped.follows(other, []string{topic}, time.Now())
	fillBuckets(t, testnats.Connect(t, rig.url), stopped)
	rig.store(t, topic)
	lost := rig.store(t, rig.inbox())
	rig.storeBeside(t)
	expire := sync.OnceFunc(func() { rig.ageOut(t, lost) })
	probe.beforeUpdate = func(key string) {
		if key == other {
			expire()
		}
	}
	if err := rig.relays.walkExpiry(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
		t.Fatalf("the walk whose next message expires inside its cycle: %v", err)
	}
	probe.beforeUpdate = nil
	rig.pass(t, walkedAge+time.Hour)
	if answer := rig.comeBack(t, expiryReturn{resume: &rig.resume}); !answer.gap {
		t.Errorf("the message at %d expired unread between two reads of one cycle, and the session is told nothing: %s", lost, answer.raw)
	}
}

func TestKnownFromIsWarnedOfAndTimedEachTimeMailLeavesUnseen(t *testing.T) {
	t.Parallel()
	const moved = "messages can have left the stream before the expiry walk read them; a session whose position is before known_from is judged by the stream's first sequence instead"
	ctx := testwait.Context(t)
	fake := clocktest.New(time.Now().Truncate(time.Millisecond))
	relay := expiryRelay(t)
	relay.relays.clock = fake
	met := countOutcomes(relay)
	rig := unwalkedExpiryRigOn(t, relay)
	requireCounts(t, met, outcomeCounts{expiryKnownFromAgeMetric: 0})
	walk := func(when string, knownFrom uint64, warned int, age time.Duration) {
		t.Helper()
		if err := rig.relays.walkExpiry(ctx, fake.Now()); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if place := rig.readPlace(t); place.KnownFrom != knownFrom {
			t.Fatalf("%s: the walk stands at %+v, want it known from %d", when, place, knownFrom)
		}
		if lines := linesIn(rig.harness.logs.String(), moved, nil); len(lines) != warned {
			t.Fatalf("%s: the walk has logged %d lines that known-from moved, want %d: %v", when, len(lines), warned, lines)
		}
		requireCounts(t, met, outcomeCounts{expiryKnownFromAgeMetric: age.Seconds()})
	}
	walk("at the first walk", 1, 0, 0)
	rig.join(t, expirySession)
	fake.Advance(time.Hour)
	walk("with nothing gone", 1, 0, time.Hour)
	for _, warned := range []int{1, 2} {
		gone := rig.storeBeside(t)
		rig.ageOut(t, gone)
		fake.Advance(time.Hour)
		walk("after a message left unseen", gone+1, warned, 0)
		fake.Advance(time.Hour)
		walk("at the next cycle", gone+1, warned, time.Hour)
		rig.requireGaps(t, "a session that sends no resume point", expiryReturn{}, false)
	}
}

func TestTheStreamsFrontSpeaksUnlessTheWalkHasSeenEachMessage(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	streamID := rig.streamID(t)
	type state struct {
		sessionID       string
		walk            session.ExpiryWalk
		registeredAfter uint64
		confirmed       []session.ExpiryKey
		position, first uint64
	}
	for _, row := range []struct {
		name   string
		change func(s *state)
		speaks bool
	}{
		{"each message after the position seen", func(*state) {}, false},
		{"a position just before known-from", func(s *state) { s.position = s.walk.KnownFrom - 1 }, false},
		{"a position two before known-from", func(s *state) { s.position = s.walk.KnownFrom - 2 }, true},
		{"a front right behind the place", func(s *state) { s.first = s.walk.Through + 1 }, false},
		{"a front past the place", func(s *state) { s.first = s.walk.Through + 2 }, true},
		{"a position at the record's first registration", func(s *state) { s.registeredAfter = s.position }, false},
		{"a position before the record's first registration", func(s *state) { s.registeredAfter = s.position + 1 }, true},
		{"a setting that drops mail early", func(s *state) { s.walk.EarlyDrop = true }, true},
		{"a place on another stream", func(s *state) { s.walk.StreamID = "another-stream" }, true},
		{"a session with no record", func(s *state) { s.sessionID = "ses_expiry_unrecorded" }, true},
		{"a position at the front of a stream that drops mail early", func(s *state) { s.walk.EarlyDrop, s.position = true, s.first-1 }, false},
		{"a confirmed front gap that brings the position to known-from", func(s *state) {
			s.position, s.confirmed = 2, []session.ExpiryKey{{StreamID: session.FrontKeyStream(streamID), Sequence: s.walk.KnownFrom - 1}}
		}, false},
		{"a confirmed front gap of another stream", func(s *state) {
			s.position, s.confirmed = 2, []session.ExpiryKey{{StreamID: session.FrontKeyStream("another-stream"), Sequence: s.walk.KnownFrom - 1}}
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := state{sessionID: rig.sessionID, walk: session.ExpiryWalk{StreamID: streamID, KnownFrom: 10, Through: 50},
				registeredAfter: 5, position: 20, first: 40}
			row.change(&s)
			rig.writePlace(t, func(walk *session.ExpiryWalk) { *walk = s.walk })
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession) error {
				record.Expiry = &session.KnownExpiry{StreamID: streamID, RegisteredAfter: s.registeredAfter, Confirmed: s.confirmed}
				return nil
			}); err != nil {
				t.Fatalf("write the session's record: %v", err)
			}
			if speaks := rig.relays.frontGap(s.sessionID, streamID, s.position, s.first, nil); speaks != row.speaks {
				t.Errorf("a front at %d tells a session at %d, with the record's boundary %d, a gap: %t, want %t (the walk: %+v)",
					s.first, s.position, s.registeredAfter, speaks, row.speaks, s.walk)
			}
		})
	}
}

func TestEachRuleOfTheStreamsFrontLeavesMailTheWalkHasSeenToIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		meets func(t *testing.T, rig *expiryRig, walk func(), told bool)
	}{
		{"a resume point", func(t *testing.T, rig *expiryRig, walk func(), told bool) {
			gone := rig.storeBeside(t)
			walk()
			rig.ageOut(t, gone)
			rig.requireGaps(t, "with a resume point before the front", expiryReturn{resume: &rig.resume}, told, false)
		}},
		{"a resume point on the unchanged path", func(t *testing.T, rig *expiryRig, walk func(), told bool) {
			back := expiryReturn{resume: &rig.resume}
			rig.attach(t, answerDone)
			rig.requireGaps(t, "before any mail left", back, false)
			kept, generation := rig.deps.consumers.registrations.get(rig.sessionID)
			if kept == nil {
				t.Fatal("UNKNOWN: the listener keeps no registration to answer unchanged")
			}
			gone := rig.storeBeside(t)
			walk()
			rig.ageOut(t, gone)
			rig.deps.consumers.heldStream.Store(&heldStreamFront{streamID: rig.streamID(t), firstSeq: gone + 1})
			rig.requireGaps(t, "with a resume point before the held front", back, told, false)
			if _, after := rig.deps.consumers.registrations.get(rig.sessionID); after != generation {
				t.Fatal("UNKNOWN: the registration took the full path, want the unchanged one")
			}
		}},
		{"a consumer made again at its resume record", func(t *testing.T, rig *expiryRig, walk func(), told bool) {
			standIn := rig.attach(t, answerDone)
			rig.store(t, rig.inbox())
			rig.finish(t, standIn)
			gone := rig.storeBeside(t)
			rig.leave(t)
			walk()
			rig.ageOut(t, gone)
			rig.requireGaps(t, "with no resume point", expiryReturn{}, told, false)
		}},
		{"a relay's start", func(t *testing.T, rig *expiryRig, walk func(), told bool) {
			rig.requireNoLoss(t, "before any mail left", expiryReturn{})
			gone := rig.storeBeside(t)
			walk()
			if err := rig.harness.client.JS().DeleteMsg(bus.Stream, gone); err != nil {
				t.Fatalf("remove the message at %d from the stream's front: %v", gone, err)
			}
			standIn := rig.attach(t, answerDone)
			rig.store(t, rig.inbox())
			var want *lossKey
			if told {
				want = &lossKey{StreamID: "front:" + rig.streamID(t), Sequence: gone}
			}
			requireFrameGapNamed(t, standIn.receive(t, 1)[0], want)
		}},
	} {
		for _, walked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, walked=%t", row.name, walked), func(t *testing.T) {
				t.Parallel()
				rig := newExpiryRig(t)
				row.meets(t, rig, func() {
					if walked {
						rig.pass(t, walkedAge)
					}
				}, !walked)
			})
		}
	}
}

func TestAPlacePastTheStreamsEndIsTakenAgainAtTheFront(t *testing.T) {
	t.Parallel()
	const old = 500
	rig := newExpiryRig(t)
	rig.writePlace(t, func(walk *session.ExpiryWalk) { walk.Through, walk.StoredAt = old, 1 })
	lost, after := rig.store(t, rig.inbox()), rig.storeBeside(t)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "once the walk took its place again", lost)
	if place := rig.readPlace(t); place.Through != after || place.KnownFrom != old+1 {
		t.Fatalf("the walk stands at %+v, want it through %d and known from %d, behind the old place whose numbers new mail takes again", place, after, old+1)
	}
	rig.ageOut(t, after)
	back := expiryReturn{resume: &rig.resume}
	told := rig.requireLoss(t, "after the message below the old place is lost", back, lost)
	rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
}

func TestARecordedLossIsToldWhereverKnownFromStands(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	rig.writePlace(t, func(walk *session.ExpiryWalk) { walk.KnownFrom = lost + 100 })
	rig.requireLoss(t, "with the loss before known-from", expiryReturn{}, lost)
}
