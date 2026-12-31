//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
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

func requireFrameWithoutGap(t *testing.T, frame relayedFrame) {
	t.Helper()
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
		recipients = 2 * int(expiryWalkTime/recordCostBehind)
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
	probe.set(func() { probe.after = func(observedBucketWrite) { fake.Advance(recordCostBehind) } })
	behind := 0
	for cycle, message := range messages {
		now := time.Now().Add(walkedAge + time.Duration(cycle)*presenceInterval)
		rig.setClock(now)
		budget, cancel := fake.WithTimeout(ctx, expiryWalkBudget)
		err := rig.walkAt(budget, now)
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
	probe.set(func() {
		probe.beforeUpdate = func(key string) {
			if key == other {
				expire()
			}
		}
	})
	if err := rig.walkAt(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
		t.Fatalf("the walk whose next message expires inside its cycle: %v", err)
	}
	probe.set(func() { probe.beforeUpdate = nil })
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
		if err := rig.walkAt(ctx, fake.Now()); err != nil {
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
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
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
			rig.requireGaps(t, "before any mail left", back, false, false)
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
			frame := standIn.receive(t, 1)[0]
			if told {
				rig.awaitReport(t, 1)
				rig.requireFrameNames(t, frame, rig.frontKey(t, gone))
			} else {
				requireFrameWithoutGap(t, frame)
			}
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

func TestANoticeThatComesBeforeItsRecordIsReadOnceTheRecordHoldsIt(t *testing.T) {
	t.Parallel()
	probe, reads := &bucketWriteProbe{}, &knownLeaderReads{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	rig.requireNoLoss(t, "before any mail left", expiryReturn{})
	gone := rig.storeBeside(t)
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, gone); err != nil {
		t.Fatalf("remove the message at %d from the stream's front: %v", gone, err)
	}
	reads.open(t, rig.url)
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
	written := make(chan struct{})
	write := sync.OnceFunc(func() { close(written) })
	t.Cleanup(write)
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key == rig.sessionID {
				<-written
			}
			return nil
		}
	})
	standIn := rig.attach(t, answerReceived)
	rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	reads.arm(rig.sessionID, func(_ context.Context, read int) error {
		if read > 1 {
			write()
		}
		return nil
	}, nil)
	rig.requireFrameNames(t, frame, rig.frontKey(t, gone))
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

func TestTheFrontsAgeIsServedWhereTheServerCannotLoadItsMessage(t *testing.T) {
	t.Parallel()
	const payload = "expiry-damaged-message"
	for _, row := range []struct {
		name    string
		damaged bool
		walked  bool
	}{{"damaged before the walk reads it", true, false}, {"damaged after the walk has passed it", true, true}, {"undamaged", false, false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			server, url := testnats.Start(t)
			url = timedURL(t, url)
			relay := newRelayRigUnownedOn(t, relayRigClient(t, url, bus.WithKeepInterval(backgroundReadsHeld)), url, relayPauseFirst, relayPauseMax)
			fake := clocktest.New(time.Now())
			relay.relays.clock = fake
			met := countOutcomes(relay)
			rig := expiryRigOn(t, relay)
			rig.join(t, expirySession)
			rig.storeBeside(t)
			subject := rig.inbox()
			kept := rig.storeRaw(t, subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, payload)))
			last := rig.storeBeside(t)
			if row.walked {
				rig.pass(t, walkedAge)
				if place := rig.readPlace(t); place.Through != last {
					t.Fatalf("UNKNOWN: the walk stands at %+v before the damage, want it through %d", place, last)
				}
			}
			streamID, conn := rig.streamID(t), rig.harness.client.Conn
			if row.damaged {
				reconnects := conn.Stats().Reconnects
				server.FlipStored(t, bus.Stream, []byte(payload))
				testwait.Eventually(t, "the listener to reconnect", func() bool { return conn.Stats().Reconnects > reconnects && conn.IsConnected() })
			}
			js := rig.harness.client.JS()
			info, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			info.Config.MaxAge, info.Config.Duplicates = time.Second, time.Second
			if _, err := js.UpdateStream(&info.Config); err != nil {
				t.Fatalf("shorten the stream's age limit: %v", err)
			}
			wantFirst := last + 1
			if row.damaged {
				wantFirst = kept
			}
			testwait.Eventually(t, "the mail to expire", func() bool {
				info, err := js.StreamInfo(bus.Stream)
				return err == nil && info.State.FirstSeq == wantFirst && info.State.Msgs <= 1
			})
			fake.Advance(walkedAge)
			for cycle, want := range []time.Duration{0, 10 * time.Minute, 20 * time.Minute} {
				err := rig.walkAt(ctx, fake.Now())
				if errors.Is(err, errExpiryUnreadable) != (row.damaged && !row.walked) {
					t.Fatalf("cycle %d ended with %v", cycle, err)
				}
				if !row.damaged {
					want = 0
				}
				requireCounts(t, met, outcomeCounts{expiryFrontOverdueMetric: want.Seconds()})
				place := seriesValue(t, met, expiryPlaceAgeMetric)
				if waits := row.damaged && !row.walked; cycle > 0 && waits != (place > 0) {
					t.Fatalf("after cycle %d the place's age is %v seconds, want one above 0 only in front of the message: %t", cycle, place, waits)
				}
				fake.Advance(10 * time.Minute)
			}
			lines := linesIn(rig.harness.logs.String(), expiryUnloadableLine, map[string]any{"level": "ERROR", "stream_id": streamID, "stream_seq": float64(kept)})
			if want := map[bool]int{true: 1}[row.damaged]; len(lines) != want {
				t.Fatalf("the listener named the message in %d ERROR lines, want %d: %v", len(lines), want, lines)
			}
		})
	}
}

func TestTheListenerSaysHowItKnowsOfALossThatItTells(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		knownBy string
		lose    func(t *testing.T, rig *expiryRig) uint64
	}{
		{"message", func(t *testing.T, rig *expiryRig) uint64 {
			lost := rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			return lost
		}},
		{"front", func(t *testing.T, rig *expiryRig) uint64 {
			first, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.ageOut(t, next)
			rig.answered(t, first)
			rig.leave(t)
			return next
		}},
	} {
		t.Run(row.knownBy, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			lost := row.lose(t, rig)
			for range 2 {
				rig.requireLoss(t, "after the loss", expiryReturn{}, lost)
			}
			lines := linesIn(rig.harness.logs.String(), "listener tells a session of missing messages", map[string]any{"level": "INFO", "session_id": rig.sessionID})
			if len(lines) != 1 || lines[0]["known_by"] != row.knownBy {
				t.Fatalf("the listener logged %v for a loss that it told twice under one key, want one line with known_by %q", lines, row.knownBy)
			}
		})
	}
}

func TestAFrontThatMovesDuringAJudgementIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, confirms := range []bool{true, false} {
		t.Run(fmt.Sprintf("a host that confirms: %t", confirms), func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			rig.join(t, expirySession)
			lost, beside := rig.store(t, rig.inbox()), rig.storeBeside(t)
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			js, err := testnats.Connect(t, rig.url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream beside the listener's connection: %v", err)
			}
			var moved atomic.Bool
			probe.set(func() {
				probe.beforeSend = func(_, key string) error {
					if key == rig.sessionID && moved.CompareAndSwap(false, true) {
						return js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: beside + 1})
					}
					return nil
				}
			})
			back := expiryReturn{resume: &rig.resume}
			if confirms {
				told := rig.requireLoss(t, "after the loss", back, lost)
				rig.requireNoLoss(t, "at the confirmation, with the front moved during the judgement", back.confirming(told))
				rig.requireNoLoss(t, "at the next registration", back)
			} else {
				rig.requireGaps(t, "after the loss, with the front moving during the judgement", back, true, false, false)
			}
			if !moved.Load() {
				t.Fatal("UNKNOWN: no write of the session's record moved the front")
			}
		})
	}
}

type frontMoves struct {
	*expiryRig
	standIn *sessionStandIn
	gone    []session.ExpiryKey
}

func (r *frontMoves) move(t *testing.T) {
	t.Helper()
	last := r.storeBeside(t)
	for sequence := streamFirstSeq(t, r.harness.client); sequence <= last; sequence++ {
		if err := r.harness.client.JS().DeleteMsg(bus.Stream, sequence); err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("remove the message at %d from the stream's front: %v", sequence, err)
		}
	}
	r.gone = append(r.gone, r.frontKey(t, last))
}

func (r *frontMoves) awaitReported(t *testing.T) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the record to report %+v", r.gone), func() ([]session.ExpiryReport, bool) {
		record, held := r.deps.known.Get(r.sessionID)
		if !held || record.Expiry == nil {
			return nil, false
		}
		return record.Expiry.Reports, slices.EqualFunc(record.Expiry.Reports, r.gone, func(report session.ExpiryReport, gone session.ExpiryKey) bool { return report.Key == gone })
	})
}

func (r *frontMoves) frameTells(t *testing.T, gone session.ExpiryKey) {
	t.Helper()
	sequence := r.store(t, r.inbox())
	r.requireFrameNames(t, r.standIn.receive(t, 1)[0], gone)
	awaitAcked(t, r.consumers, r.sessionID, sequence)
}

func TestARegistrationThatARelayStartsAfterLeavesItsFrontGapsToItsFrames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		start func(t *testing.T, rig *frontMoves)
	}{
		{"a start on the consumer as it was listed before the registration", func(*testing.T, *frontMoves) {}},
		{"a second start, after the front moved again", func(t *testing.T, rig *frontMoves) {
			rig.frameTells(t, rig.gone[0])
			rig.move(t)
			if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the session-consumer connection, so that the relay starts again: %v", err)
			}
			rig.awaitReported(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := expiryRelay(t)
			onStillClock(relay.deps, heldToTheGiveUpOn(t, clocktest.New(time.Now())))
			rig := &frontMoves{expiryRig: expiryRigOn(t, relay)}
			rig.join(t, expirySession)
			rig.requireNoLoss(t, "before any mail left", expiryReturn{})
			rig.standIn = startSessionStandIn(t, rig.url, rig.sessionID, answerDone)
			rig.move(t)

			consumers := rig.deps.consumers
			hold := func(hook *func()) (reached chan struct{}, release func()) {
				reached, held := make(chan struct{}), make(chan struct{})
				release = sync.OnceFunc(func() { close(held) })
				t.Cleanup(release)
				*hook = sync.OnceFunc(func() {
					close(reached)
					<-held
				})
				return reached, release
			}
			registering, register := hold(&consumers.beforeRegister)
			answering, answer := hold(&consumers.beforeAnswer)
			body, answers := rig.registration(t, expiryReturn{confirms: true}), make(chan *httptest.ResponseRecorder, 1)
			go func() { answers <- rig.send(t, body) }()
			testwait.Receive(t, "the registration to come to its consumer call", registering)
			unlock := consumers.locks.lock(rig.sessionID)
			register()
			awaitLockUsers(t, &consumers.locks, rig.sessionID, 2)
			rig.relays.setOwned(true)
			awaitLockUsers(t, &consumers.locks, rig.sessionID, 3)
			unlock()
			testwait.Receive(t, "the registration to come to its record's write", answering)
			rig.awaitReported(t)
			rig.relays.framesMu.Lock()
			for record := range rig.relays.records {
				if run := record.owner; run.listedAt == 0 || run.restartedAt.Load() != run.listedAt {
					t.Errorf("UNKNOWN: the relay started at mark %d, want it to keep its consumer as it was listed at mark %d", run.restartedAt.Load(), run.listedAt)
				}
			}
			rig.relays.framesMu.Unlock()
			row.start(t, rig)
			answer()
			requireNoLossIn(t, "at the registration, with each front gap left to the first frame of its relay's start", expiryAnswerOf(t, testwait.Receive(t, "the registration's answer", answers)))
			rig.frameTells(t, rig.gone[len(rig.gone)-1])
		})
	}
}
