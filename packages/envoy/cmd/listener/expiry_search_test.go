package main

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *expiryRig) answered(t *testing.T, sequence uint64) {
	t.Helper()
	r.relays.settleAnswered(r.sessionID, session.ExpiryKey{StreamID: r.streamID(t), Sequence: sequence})
}

func TestASearchThatRunsOutOfTimeGoesOnInEachCycle(t *testing.T) {
	t.Parallel()
	const beside = "ses_expiry_beside_search"
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("for a stopped session: %t", stopped), func(t *testing.T) {
			t.Parallel()
			rig, misses := missedReadsRig(t)
			fake := clocktest.New(time.Now())
			rig.relays.clock = fake
			rig.join(t, beside)
			besideFirst, besideNext := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			rig.join(t, expirySession)
			alone := rig.storeProjectMail(t, "INFRA")
			var others []uint64
			for range 5 {
				others = append(others, rig.store(t, rig.inbox()))
			}
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk", alone, others[0])
			for _, sequence := range others {
				misses.add(missedRead{sequence: sequence, subject: rig.inbox(), before: func() { fake.Advance(expirySearchBudget/2 + time.Millisecond) }, times: math.MaxInt})
			}
			if stopped {
				rig.saveSettled(t, alone, alone)
				rig.leave(t)
			} else {
				rig.answered(t, alone)
			}
			// Both sessions share the clock that a try moves past its limit, so no try runs while the other one answers.
			rig.awaitSearches(t)
			rig.sessionID = beside
			rig.answered(t, besideFirst)
			rig.awaitSearches(t)
			if len(rig.readExpiry(t, expirySession).Open) == 0 {
				t.Fatal("UNKNOWN: the long search ended in its first try, so the other session answers beside none")
			}
			rig.requireOwed(t, "beside the long search", besideNext)
			cycles := 0
			for place := uint64(0); len(rig.readExpiry(t, expirySession).Open) > 0; cycles++ {
				if next := rig.readExpiry(t, expirySession).Open[0].Sequence; cycles > 0 && next <= place {
					t.Fatalf("cycle %d left the search's place at %d, want it past the %d of the cycle before", cycles, next, place)
				} else {
					place = next
				}
				rig.pass(t, walkedAge+time.Duration(cycles+1)*presenceInterval)
			}
			if cycles < 2 {
				t.Fatalf("UNKNOWN: the search ended after %d cycles, so no try of it ran out of time", cycles)
			}
			rig.sessionID = expirySession
			rig.requireOwed(t, "once the search has read all of its session's mail", others[0])
			rig.requireNoLoss(t, "with everything still stored", expiryReturn{})
		})
	}
}

func TestASearchFindsAMessageThatARunningCycleHasPassed(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	first := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the first cycle", first)
	second := rig.store(t, rig.inbox())
	settled := false
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if !isWalkPlace(key) || settled {
				return nil
			}
			settled = true
			rig.answered(t, first)
			return callbackStep(t, rig.awaitSearches)
		}
	})
	rig.pass(t, walkedAge+expiryWalkLease)
	probe.set(func() { probe.beforeSend = nil })
	if place := rig.readPlace(t); !settled || place.Through < second {
		t.Fatalf("UNKNOWN: the first message was answered before the cycle saved its place: %t, and the place is %+v, want it through %d", settled, place, second)
	}
	rig.requireOwed(t, "with the second message passed by the cycle's own copy, and the first one's search ended before the place was saved", second)
}

func TestASearchFindsEachMessageThatAnotherBuildHadCovered(t *testing.T) {
	t.Parallel()
	for _, build := range []string{"", "an earlier build"} {
		t.Run(fmt.Sprintf("a record marked %q", build), func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			first, second := rig.storeProjectMail(t, "ACME"), rig.storeProjectMail(t, "ACME")
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the first cycle", first)
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				owed := &record.Expiry.Owed[0]
				owed.AccessFacts.EdgeRules = append(slices.Clone(owed.AccessFacts.EdgeRules), session.ExpiryAccessRule{Project: "ACME"})
				owed.Build = build
				return nil
			}); err != nil {
				t.Fatalf("give the owed message the access facts of another build: %v", err)
			}
			third := rig.storeProjectMail(t, "ACME")
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "with the third message passed by this build", first, third)
			rig.answered(t, first)
			rig.awaitSearches(t)
			rig.requireOwed(t, "after the answer to the first message", second)
			rig.answered(t, second)
			rig.awaitSearches(t)
			rig.requireOwed(t, "after the answer to the second message", third)
			rig.ageOut(t, third)
			rig.requireLoss(t, "after the third message expired unread", expiryReturn{resume: &rig.resume}, third)
		})
	}
}

func TestALossIsToldAfterTheListenerLearnsItsRepositorysNewName(t *testing.T) {
	t.Parallel()
	former, current := contracts.GithubRepositoryPrefix("acme", "old-widgets"), contracts.GithubRepositoryPrefix("acme", "widgets")
	topics := []string{former + ".ci.>"}
	rig := newExpiryRig(t, topics...)
	var stored []uint64
	for _, delivery := range []string{"d1", "d2", "d3"} {
		_, item := expiryCIMailOf(t, delivery)
		item.Topic = strings.Replace(item.Topic, current, former, 1)
		stored = append(stored, rig.storeRaw(t, item.Topic, marshalListenerEnvelope(t, item)))
	}
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", stored[0])
	before := rig.readExpiry(t, rig.sessionID).Owed[0].AccessFacts
	renames, err := ghrename.Parse("acme/old-widgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	rig.relays.cfg.repositoryRenames, rig.relays.expiry.build = renames, expiryBuild(renames)
	rig.answered(t, stored[0])
	rig.awaitSearches(t)
	rig.requireOwed(t, "after the answer to the first message", stored[1])
	if after := rig.readExpiry(t, rig.sessionID).Owed[0].AccessFacts; after.Equal(before) {
		t.Fatalf("UNKNOWN: the new name changes nothing of the access facts %+v", before)
	}
	rig.ageOut(t, stored[1])
	rig.requireLoss(t, "after the second message expired unread", expiryReturn{topics: topics, resume: &rig.resume}, stored[1])
}

func TestAFrontThatMovesDuringASearchIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, confirms := range []bool{true, false} {
		t.Run(fmt.Sprintf("a host that confirms: %t", confirms), func(t *testing.T) {
			t.Parallel()
			rig, misses := missedReadsRig(t)
			rig.join(t, expirySession)
			lost, beside := rig.store(t, rig.inbox()), rig.storeBeside(t)
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			js, err := testnats.Connect(t, rig.url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream beside the listener's connection: %v", err)
			}
			misses.add(missedRead{sequence: beside, subject: rig.inbox(), times: 1, before: func() {
				if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: beside + 1}); err != nil {
					t.Errorf("remove the message at %d during the search: %v", beside, err)
				}
			}})
			back := expiryReturn{resume: &rig.resume}
			if !confirms {
				rig.requireGaps(t, "after the loss, with the front moving during the search", back, true, false, false)
				misses.requireMet(t)
				return
			}
			told := rig.requireLoss(t, "after the loss", back, lost)
			misses.requireMet(t)
			rig.requireNoLoss(t, "at the confirmation, with the front moved during the search", back.confirming(told))
			rig.requireNoLoss(t, "at the next registration", back)
		})
	}
}

func TestSearchesShareOneLimitThatHoldsNoSessionBack(t *testing.T) {
	t.Parallel()
	const besideWalk, inRound = 12, 3
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.relays.clock = clocktest.New(time.Now())
	first, next := map[string]uint64{}, map[string]uint64{}
	join := func(sessionID string) {
		rig.join(t, sessionID)
		first[sessionID], next[sessionID] = rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	}
	var searched []string
	for i := range besideWalk + inRound {
		searched = append(searched, fmt.Sprintf("ses_expiry_searched_%02d", i))
		join(searched[i])
	}
	const other = "ses_expiry_beside_searches"
	join(other)
	rig.pass(t, walkedAge)
	streamID := rig.streamID(t)
	for sessionID, sequence := range first {
		if err := rig.deps.known.UpdateExpiry(testwait.Context(t), sessionID, func(record *session.KnownSession, _ uint64) error {
			record.Expiry.KeepSettled(session.ExpirySettled{StreamID: streamID, FirstSequence: sequence, Sequence: sequence})
			return nil
		}); err != nil {
			t.Fatalf("settle the owed message of %s: %v", sessionID, err)
		}
	}

	var writing atomic.Int32
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if slices.Contains(searched, key) {
				writing.Add(1)
				<-release
			}
			return nil
		}
	})
	for _, sessionID := range searched[:besideWalk] {
		rig.relays.searchBeside(sessionID)
	}
	rig.relays.searchRound(true)
	testwait.Eventually(t, "the first searches to write what they found", func() bool { return writing.Load() >= expirySearchesAtOnce })

	rig.sessionID = other
	requireStatus(t, rig.send(t, rig.registration(t, expiryReturn{epoch: "epoch-2"})), http.StatusOK, "a registration beside the searches")
	rig.leave(t)
	if testwait.Holds(500*time.Millisecond, 10*time.Millisecond, func() bool { return writing.Load() > expirySearchesAtOnce }) {
		t.Errorf("%d searches run at once, want %d", writing.Load(), expirySearchesAtOnce)
	}
	let()
	for sessionID, sequence := range next {
		rig.sessionID = sessionID
		rig.requireOwed(t, "once the searches have ended", sequence)
	}
}

func TestASearchThatDoesNotEndForAnHourIsNamedOnce(t *testing.T) {
	t.Parallel()
	rig, misses := missedReadsRig(t)
	fake := clocktest.New(time.Now())
	rig.relays.clock = fake
	rig.join(t, expirySession)
	first, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	misses.add(missedRead{sequence: next, subject: rig.inbox(), asks: pastEveryMessage, times: math.MaxInt})
	rig.answered(t, first)
	for step, want := range []int{0, 1, 1} {
		rig.pass(t, walkedAge+time.Duration(step+1)*presenceInterval)
		if lines := linesIn(rig.harness.logs.String(), expirySearchOverdueLine, map[string]any{"level": "WARN", "session_id": rig.sessionID}); len(lines) != want {
			t.Fatalf("after %d hours the listener has named the search in %d lines, want %d: %v", step, len(lines), want, lines)
		}
		fake.Advance(expirySearchOverdue + time.Minute)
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

func damageStored(t *testing.T, server *testnats.Server, stream string, stored []byte) {
	t.Helper()
	server.Stop(t)
	defer server.Start(t)
	blocks, err := filepath.Glob(filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "*.blk"))
	if err != nil {
		t.Fatalf("list the stream's blocks: %v", err)
	}
	for _, block := range blocks {
		data, err := os.ReadFile(block)
		if err != nil {
			t.Fatalf("read the block: %v", err)
		}
		if at := bytes.Index(data, stored); at >= 0 {
			data[at] ^= 1
			if err := os.WriteFile(block, data, 0o600); err != nil {
				t.Fatalf("write the damaged block: %v", err)
			}
			return
		}
	}
	t.Fatalf("no block of %s holds %q", stream, stored)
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
				damageStored(t, server, bus.Stream, []byte(payload))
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
				err := rig.relays.walkExpiry(ctx, fake.Now())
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
