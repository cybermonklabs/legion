package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const pastEveryMessage = uint64(1) << 62

const storedReads = "$JS.API.STREAM.MSG.GET." + bus.Stream

// missedRead changes what a read of sequence asks the server for, so the server itself gives the answer it gives
// for a message it cannot load: none, or a later one.
type missedRead struct {
	sequence uint64
	exact    bool
	filter   string
	subject  string
	asks     uint64
	before   func()
	times    int
}

type missedReads struct {
	mu    sync.Mutex
	rules []*missedRead
	url   string
}

func (m *missedReads) add(rule missedRead) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules = append(m.rules, &rule)
}

func (m *missedReads) clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules = nil
}

func (m *missedReads) requireMet(t *testing.T) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rule := range m.rules {
		if rule.times > 0 {
			t.Fatalf("UNKNOWN: no read of the message at %d was left to miss: %+v", rule.sequence, *rule)
		}
	}
}

func (m *missedReads) take(sequence uint64, filter string) *missedRead {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rule := range m.rules {
		if rule.times > 0 && rule.sequence == sequence && rule.exact == (filter == "") &&
			(rule.filter == "" || rule.filter == filter) && (rule.subject == "" || bus.SubjectContains(filter, rule.subject)) {
			rule.times--
			taken := *rule
			return &taken
		}
	}
	return nil
}

func (m *missedReads) rewrite(data []byte) ([]byte, error) {
	var asked struct {
		Sequence uint64 `json:"seq"`
		Filter   string `json:"next_by_subj"`
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &asked); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	rule := m.take(asked.Sequence, asked.Filter)
	if rule == nil {
		return data, nil
	}
	if rule.before != nil {
		rule.before()
	}
	if rule.asks == 0 {
		return data, nil
	}
	fields["seq"] = json.RawMessage(strconv.FormatUint(rule.asks, 10))
	return json.Marshal(fields)
}

func missedReadsRig(t *testing.T, options ...session.KnownSessionsOption) (*expiryRig, *missedReads) {
	t.Helper()
	misses := &missedReads{}
	url := testnats.URL(t)
	misses.url = testnats.StartPublishRewriteRelayOn(t, url, storedReads, misses.rewrite).URL()
	client := relayRigClient(t, misses.url, bus.WithKeepInterval(backgroundReadsHeld))
	return expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax), options...), misses
}

func (r *expiryRig) saveSettled(t *testing.T, first, through uint64) {
	t.Helper()
	position := session.ExpirySettled{StreamID: r.streamID(t), FirstSequence: first, Sequence: through}
	if err := r.deps.known.UpdateExpiry(testwait.Context(t), r.sessionID, func(record *session.KnownSession) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: position.StreamID}
		}
		record.Expiry.KeepSettled(position)
		return nil
	}); err != nil {
		t.Fatalf("save the position of %s: %v", r.sessionID, err)
	}
}

func (r *expiryRig) requireOwed(t *testing.T, when string, want ...uint64) {
	t.Helper()
	owed := expirySequences(r.readExpiry(t, r.sessionID).Owed)
	slices.Sort(owed)
	if !slices.Equal(owed, want) {
		t.Fatalf("%s: %s is owed %v, want %v", when, r.sessionID, owed, want)
	}
}

func TestTheWalkPassesNoStoredMessageThatOneAnswerSkipped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		missed int
		later  bool
	}{
		{name: "not found at a cycle's start", missed: 0},
		{name: "a later message at a cycle's start", missed: 0, later: true},
		{name: "not found inside a cycle", missed: 1},
		{name: "a later message inside a cycle", missed: 1, later: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, misses := missedReadsRig(t)
			sessions := []string{"ses_expiry_skip_one", "ses_expiry_skip_two", "ses_expiry_skip_three"}
			messages := make([]uint64, len(sessions))
			for _, sessionID := range sessions {
				rig.join(t, sessionID)
			}
			for i, sessionID := range sessions {
				messages[i] = rig.store(t, contracts.LegacyAgentSubject(sessionID))
			}
			missed := missedRead{sequence: messages[row.missed], asks: pastEveryMessage, times: 1}
			if row.later {
				missed.asks = messages[row.missed+1]
			}
			misses.add(missed)
			if err := rig.relays.walkExpiry(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
				t.Fatalf("the walk over the skipped message: %v", err)
			}
			misses.requireMet(t)
			rig.ageOut(t, messages[2])
			rig.sessionID = sessions[row.missed]
			rig.requireLoss(t, "after the skipped message expired unread", expiryReturn{}, messages[row.missed])
		})
	}
}

func TestASkippedSequenceBeforeAStoredOneIsProvenByAFrontReadAfterItsOwnMiss(t *testing.T) {
	t.Parallel()
	rig, misses := missedReadsRig(t)
	rig.join(t, expirySession)
	js, err := testnats.Connect(t, rig.url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream beside the listener's connection: %v", err)
	}
	lost, kept, later := rig.store(t, rig.inbox()), rig.storeBeside(t), rig.storeBeside(t)
	misses.add(missedRead{sequence: lost, asks: later, times: 1})
	misses.add(missedRead{sequence: lost, exact: true, times: 1, before: func() {
		if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: lost + 1}); err != nil {
			t.Errorf("remove the message at %d before the walk's read of it: %v", lost, err)
		}
	}})
	if err := rig.relays.walkExpiry(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
		t.Fatalf("the walk over the message that expires between two of its reads: %v", err)
	}
	misses.requireMet(t)
	if place := rig.readPlace(t); place.Through != later || place.KnownFrom != kept {
		t.Errorf("the walk stands at %+v, want it through %d and known from %d, behind the message that expired unread at %d", place, later, kept, lost)
	}
	rig.requireFront(t, "after the message expired between two reads of one answer", expiryReturn{resume: &rig.resume}, lost)
}

func TestAnOwedMessageThatItsReadsMissIsNoLossWhileTheFrontIsBeforeIt(t *testing.T) {
	t.Parallel()
	for _, times := range []int{1, 2} {
		t.Run(fmt.Sprintf("missed %d times", times), func(t *testing.T) {
			t.Parallel()
			rig, misses := missedReadsRig(t)
			rig.join(t, expirySession)
			owed := rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			misses.add(missedRead{sequence: owed, exact: true, asks: pastEveryMessage, times: times})
			rig.requireNoLoss(t, "while the message is stored", expiryReturn{})
			misses.requireMet(t)
			rig.requireOwed(t, "after the missed reads", owed)
			rig.ageOut(t, owed)
			rig.requireLoss(t, "once the message is lost", expiryReturn{}, owed)
		})
	}
}

func TestTheWalkWaitsBeforeAMessageTheServerCannotLoad(t *testing.T) {
	t.Parallel()
	const warned = "the server holds a message that it cannot load; the expiry walk waits before it until the server loads it or it expires"
	for _, row := range []struct {
		name    string
		later   bool
		deletes bool
	}{
		{"with its whole block, so the server answers none", false, false},
		{"alone, so the server answers a later one", true, false},
		{"beside a deleted one", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, misses := missedReadsRig(t)
			rig.join(t, expirySession)
			first, before := rig.storeBeside(t), rig.storeBeside(t)
			unreadable, last := rig.store(t, rig.inbox()), rig.storeBeside(t)
			answered := pastEveryMessage
			if row.later {
				answered = last
			}
			misses.add(missedRead{sequence: unreadable, asks: answered, times: math.MaxInt})
			if row.deletes {
				if err := rig.harness.client.JS().DeleteMsg(bus.Stream, before); err != nil {
					t.Fatalf("delete the message at %d: %v", before, err)
				}
				misses.add(missedRead{sequence: before, asks: answered, times: math.MaxInt})
			}
			misses.add(missedRead{sequence: unreadable, exact: true, asks: pastEveryMessage, times: math.MaxInt})
			walk := func(cycle int) error {
				return rig.relays.walkExpiry(testwait.Context(t), time.Now().Add(walkedAge+time.Duration(cycle)*presenceInterval))
			}
			for cycle := range 2 {
				if err := walk(cycle); !errors.Is(err, errExpiryUnreadable) {
					t.Fatalf("cycle %d over a message that the server holds and cannot load: %v, want %v", cycle, err, errExpiryUnreadable)
				}
				if lines := linesIn(rig.harness.logs.String(), warned, map[string]any{"level": "ERROR", "stream_seq": float64(unreadable)}); len(lines) != 1 {
					t.Fatalf("after cycle %d the walk has named the message in %d ERROR lines, want 1: %v", cycle, len(lines), lines)
				}
				if place := rig.readPlace(t); place.Through != before || place.KnownFrom > first {
					t.Fatalf("cycle %d left the walk at %+v, want it through the message at %d and before the one at %d", cycle, place, before, unreadable)
				}
				if age := rig.relays.expiryPlaceAgeSeconds(); age == 0 {
					t.Fatalf("after cycle %d the place's age is 0, which says that the walk has passed every message", cycle)
				}
			}
			misses.clear()
			if err := walk(2); err != nil {
				t.Fatalf("the walk once the server loads the message again: %v", err)
			}
			rig.ageOut(t, last)
			rig.requireLoss(t, "after the message expired unread", expiryReturn{}, unreadable)
		})
	}
}

func TestARestartedListenerTellsTheAgeOfTheMessageItWaitsBefore(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, misses := missedReadsRig(t)
	rig.join(t, expirySession)
	rig.storeBeside(t)
	unreadable := rig.store(t, rig.inbox())
	misses.add(missedRead{sequence: unreadable, asks: pastEveryMessage, times: math.MaxInt})
	misses.add(missedRead{sequence: unreadable, exact: true, asks: pastEveryMessage, times: math.MaxInt})
	start := time.Now().Add(walkedAge)
	if err := rig.relays.walkExpiry(ctx, start); !errors.Is(err, errExpiryUnreadable) {
		t.Fatalf("the walk to a message that the server cannot load: %v, want %v", err, errExpiryUnreadable)
	}
	for _, row := range []struct {
		name  string
		after time.Duration
	}{{"beside the listener that walks", presenceInterval}, {"once its lease has ended", expiryWalkLease}} {
		restarted := newRelayRigUnownedOn(t, relayRigClient(t, misses.url, bus.WithKeepInterval(backgroundReadsHeld)), rig.url, relayPauseFirst, relayPauseMax)
		restarted.relays.clock = clocktest.New(start.Add(row.after))
		met := countOutcomes(restarted)
		again := unwalkedExpiryRigOn(t, restarted)
		if err := again.relays.walkExpiry(ctx, start.Add(row.after)); !errors.Is(err, errExpiryUnreadable) {
			t.Fatalf("the walk of a restarted listener %s: %v, want %v", row.name, err, errExpiryUnreadable)
		}
		if age := seriesValue(t, met, expiryPlaceAgeMetric); age < walkedAge.Seconds() || age > (walkedAge+time.Hour).Seconds() {
			t.Errorf("a restarted listener %s, in front of a message about %s old, serves the place's age as %v seconds", row.name, walkedAge, age)
		}
	}
}

func TestTheWalkReadsTheListOfDeletedSequencesOnceForEachItLacks(t *testing.T) {
	t.Parallel()
	var lists atomic.Int64
	relayed := testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream, func(request []byte) ([]byte, error) {
		if bytes.Contains(request, []byte("deleted_details")) {
			lists.Add(1)
		}
		return request, nil
	})
	rig := expiryRigOn(t, newRelayRigUnownedOn(t, relayRigClient(t, relayed.URL(), bus.WithKeepInterval(backgroundReadsHeld)), relayed.URL(), relayPauseFirst, relayPauseMax))
	hole := func() {
		t.Helper()
		deleted := rig.storeBeside(t)
		rig.storeBeside(t)
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, deleted); err != nil {
			t.Fatalf("delete the message at %d: %v", deleted, err)
		}
	}
	rig.storeBeside(t)
	hole()
	hole()
	for cycle, want := range []int64{1, 1, 2} {
		if cycle == 2 {
			hole()
		}
		rig.pass(t, walkedAge+time.Duration(cycle)*presenceInterval)
		if got := lists.Load(); got != want {
			t.Fatalf("after cycle %d the walk had read the list of deleted sequences %d times, want %d", cycle, got, want)
		}
	}
}

func TestASkippedSequenceIsJudgedWithNoListWhereNoneIsNeededOrOneIsTooLong(t *testing.T) {
	t.Parallel()
	relays := &sessionRelays{}
	for deleted, want := range map[int]uint64{0: 7, expiryDeletedListed + 1: 0} {
		c := &expiryCycle{stream: bus.ExpiryStreamState{Deleted: deleted}}
		if got, err := relays.firstUndeletedExpiry(t.Context(), c, 7, 9); err != nil || got != want {
			t.Errorf("of a stream with %d deleted sequences, the first undeleted one from 7 through 9 is %d (%v), want %d", deleted, got, err, want)
		}
	}
}

func TestTheWalkWarnsEachTimeTheStreamHasTooManyDeletedSequencesToList(t *testing.T) {
	t.Parallel()
	const warned = "the stream has more deleted sequences than the expiry walk reads a list of; until it has fewer, a message that the server cannot load counts as deleted, and its loss is told to nobody"
	rig := newExpiryRig(t)
	for step, row := range []struct{ deleted, lines int }{
		{expiryDeletedListed, 0}, {expiryDeletedListed + 1, 1}, {expiryDeletedListed + 2, 1}, {expiryDeletedListed, 1}, {expiryDeletedListed + 3, 2},
	} {
		rig.relays.noteExpiryDeletions(bus.ExpiryStreamState{StreamID: rig.streamID(t), Deleted: row.deleted})
		lines := linesIn(rig.harness.logs.String(), warned, map[string]any{"level": "WARN"})
		if len(lines) != row.lines {
			t.Fatalf("step %d, with %d deleted sequences: %d WARN lines, want %d: %v", step, row.deleted, len(lines), row.lines, lines)
		}
		if row.deleted > expiryDeletedListed && step != 2 && lines[len(lines)-1]["num_deleted"] != float64(row.deleted) {
			t.Fatalf("step %d: the WARN names %v deleted sequences, want %d", step, lines[len(lines)-1]["num_deleted"], row.deleted)
		}
	}
}

func TestARefillKeepsItsPlaceAtAMessageTheServerCannotLoad(t *testing.T) {
	t.Parallel()
	for _, loads := range []bool{true, false} {
		t.Run(fmt.Sprintf("it loads before it expires: %t", loads), func(t *testing.T) {
			t.Parallel()
			rig, misses := missedReadsRig(t)
			rig.join(t, expirySession)
			settled, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			misses.add(missedRead{sequence: next, subject: rig.inbox(), asks: pastEveryMessage, times: math.MaxInt})
			rig.relays.settleExpiry(rig.sessionID, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: settled})
			held := rig.readExpiry(t, rig.sessionID)
			if len(held.Owed)+len(held.Lost) != 0 || len(held.Refill) != 1 || held.Refill[0].From != next {
				t.Fatalf("a search that met a message the server cannot load left owed %v, lost %v and the places %+v, want only the place %d",
					expirySequences(held.Owed), expirySequences(held.Lost), held.Refill, next)
			}
			if loads {
				misses.clear()
				rig.requireNoLoss(t, "while the message is stored", expiryReturn{})
				rig.requireOwed(t, "once the server loads it", next)
			}
			rig.ageOut(t, next)
			rig.requireLoss(t, "after it expired unread", expiryReturn{}, next)
		})
	}
}

func TestARefillAsksAgainBeforeAMissEndsItsSearch(t *testing.T) {
	t.Parallel()
	rig, misses := missedReadsRig(t)
	rig.join(t, expirySession)
	settled, next := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	misses.add(missedRead{sequence: next, subject: rig.inbox(), asks: pastEveryMessage, times: 1})
	rig.relays.settleExpiry(rig.sessionID, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: settled})
	misses.requireMet(t)
	rig.requireOwed(t, "after the first message is settled", next)
	rig.ageOut(t, next)
	rig.requireLoss(t, "once the next message is lost", expiryReturn{}, next)
}

func TestMailThatExpiredBehindASettledMessageIsALossUnlessASavedPositionCoversIt(t *testing.T) {
	t.Parallel()
	done := func(times int) func(t *testing.T, rig *expiryRig, settled, _ uint64) {
		return func(t *testing.T, rig *expiryRig, settled, _ uint64) {
			for range times {
				rig.relays.settleExpiry(rig.sessionID, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: settled})
			}
		}
	}
	for _, row := range []struct {
		name   string
		settle func(t *testing.T, rig *expiryRig, settled, next uint64)
		told   bool
	}{
		{"a late done", done(1), true},
		{"a late done sent again", done(2), true},
		{"a saved position at the settled message", func(t *testing.T, rig *expiryRig, settled, _ uint64) {
			rig.saveSettled(t, settled, settled)
		}, true},
		{"a saved position just before the next message of the set", func(t *testing.T, rig *expiryRig, settled, next uint64) {
			rig.saveSettled(t, settled, next-1)
		}, true},
		{"a saved position at the next message of the set", func(t *testing.T, rig *expiryRig, settled, next uint64) {
			rig.saveSettled(t, settled, next)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			settled, between, next := rig.store(t, rig.inbox()), rig.storeBeside(t), rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk", settled)
			rig.ageOut(t, next)
			awaitAcked(t, rig.consumers, rig.sessionID, next)
			row.settle(t, rig, settled, next)
			if !row.told {
				rig.requireNoLoss(t, "with everything that left covered", expiryReturn{})
				return
			}
			told := rig.requireLoss(t, "with the next message of the set gone unread", expiryReturn{}, between)
			rig.requireNoLoss(t, "at the confirmation", expiryReturn{}.confirming(told))
		})
	}
}

func TestALossKnownOnlyByTheMessageBeforeItSharesNoKeyWithAnother(t *testing.T) {
	t.Parallel()
	access, rig := privateExpiryRig(t)
	settled, forbidden := rig.storeProjectMail(t, "INFRA"), rig.storeProjectMail(t, "PRIV")
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", settled, forbidden)
	access.makePrivate(t, "PRIV")
	rig.ageOut(t, forbidden)
	rig.relays.settleExpiry(rig.sessionID, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: settled})
	back := expiryReturn{confirms: true}
	first := rig.comeBack(t, back)
	if first.key == nil {
		t.Fatalf("UNKNOWN: with what followed the settled message gone unread, the answer names no loss: %s", first.raw)
	}
	rig.requireNoLoss(t, "at its confirmation, with PRIV forbidden", back.confirming(first.key))
	access.makePublic(t, "PRIV")
	second := rig.comeBack(t, back)
	if second.key == nil || *second.key == *first.key {
		t.Errorf("once PRIV is permitted, its message at %d, lost unread, is told by the answer %s, want a key other than %+v, which the host has confirmed", forbidden, second.raw, *first.key)
	}
}

func TestAMessageAnsweredBesideASettlingWriteIsNoLoss(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("after the write's reads: %t", late), func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			rig.join(t, expirySession)
			first, second := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk", first)
			standIn := rig.attach(t, func(relayedFrame) []string { return []string{bus.RelayReplyReceived} })
			frames := standIn.receive(t, 2)
			answerSecond := func(t testing.TB) {
				t.Helper()
				standIn.reply(frames[1], bus.RelayReplyDone)
				testwait.Eventually(t, "the listener to acknowledge the second message", func() bool {
					info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
					return err == nil && info.NumAckPending == 1
				})
			}
			if late {
				var reached atomic.Bool
				probe.beforeSend = func(_, key string) error {
					if key == rig.sessionID && reached.CompareAndSwap(false, true) {
						return callbackStep(t, answerSecond)
					}
					return nil
				}
			} else {
				answerSecond(t)
			}
			standIn.reply(frames[0], bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, rig.sessionID, second)
			probe.beforeSend = nil
			rig.ageOut(t, second)
			rig.requireNoLoss(t, "after both messages were answered and expired", expiryReturn{})
		})
	}
}

func TestARefillAtItsBoundKeepsItsPlaceAndRecordsNoEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		first bool
	}{{"the search goes on", false}, {"the front passes the place first", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := expiryRelay(t)
			relay.relays.clock = clocktest.New(time.Now())
			rig := expiryRigOn(t, relay)
			rig.join(t, expirySession)
			subjects := slices.Repeat([]string{rig.inbox()}, expiryRefillReads+3)
			messages := storeExpiryReadAheadMail(t, rig, subjects)
			settled, bound, next := messages[0], messages[expiryRefillReads+1], messages[expiryRefillReads+2]
			rig.saveSettled(t, messages[1], bound)
			rig.pass(t, walkedAge)
			rig.requireOwed(t, "after the walk", settled)
			rig.relays.settleExpiry(rig.sessionID, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: settled})
			held := rig.readExpiry(t, rig.sessionID)
			if len(held.Owed)+len(held.Lost) != 0 || len(held.Refill) == 0 || held.Refill[0].From != bound {
				t.Fatalf("a refill that read %d settled messages left owed %v, lost %v and the places %+v, want only the place %d",
					expiryRefillReads, expirySequences(held.Owed), expirySequences(held.Lost), held.Refill, bound)
			}
			lost := bound
			if !row.first {
				rig.requireNoLoss(t, "while the next message is stored", expiryReturn{})
				rig.requireOwed(t, "after the search went on", next)
				lost = next
			}
			rig.ageOut(t, next)
			rig.requireLoss(t, "after the next message is lost", expiryReturn{}, lost)
		})
	}
}

func TestAFloorAnsweredOnceTheMessagesReadWasSentDoesNotShowItRead(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, proxy.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	rig := expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax))
	rig.join(t, expirySession, issueWild)
	rig.storeBeside(t)
	during, ahead := rig.store(t, "notifications.dispatch.issue.PUB.PUB-1.comment.created"), rig.store(t, privEvent)
	floor := proxy.Withhold(causeInfoSubject(fixedConsumerName(t, rig.sessionID)), "")
	t.Cleanup(floor.Release)
	wire := watchCauseWire(t, url, "_INBOX.>")
	ended := make(chan error, 1)
	go func() { ended <- rig.relays.walkExpiry(testwait.Context(t), time.Now().Add(walkedAge)) }()
	testwait.Receive(t, "the read of the session's floor to be held", floor.Held())
	for {
		msg := testwait.Receive(t, "the answer to the read ahead of the last message", wire.messages)
		var answer struct {
			Message struct {
				Sequence uint64 `json:"seq"`
				Subject  string `json:"subject"`
			} `json:"message"`
		}
		if json.Unmarshal(msg.Data, &answer) == nil && answer.Message.Sequence == ahead && answer.Message.Subject == privEvent {
			break
		}
	}
	rig.ageOut(t, ahead)
	awaitAcked(t, rig.consumers, rig.sessionID, ahead)
	floor.Release()
	if err := testwait.Receive(t, "the walk to end", ended); err != nil {
		t.Fatalf("the walk: %v", err)
	}
	if order := rig.relays.expiry.floors[rig.sessionID].order; order != 2 {
		t.Fatalf("UNKNOWN: the floor was answered after %d reads ahead, want the 2 that make its order that of the last message's read", order)
	}
	if lost := expirySequences(rig.readExpiry(t, rig.sessionID).Lost); !slices.Equal(lost, []uint64{during, ahead}) {
		t.Fatalf("with a floor that moved past both messages as they expired, %s lost %v, want %v", rig.sessionID, lost, []uint64{during, ahead})
	}
}
