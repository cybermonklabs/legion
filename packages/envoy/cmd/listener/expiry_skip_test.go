//go:build testhooks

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

type missedRead struct {
	sequence uint64
	exact    bool
	filter   string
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
		if rule.times > 0 && rule.sequence == sequence && rule.exact == (filter == "") && (rule.filter == "" || rule.filter == filter) {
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
	url := expiryURL(t)
	misses.url = testnats.StartPublishRewriteRelayOn(t, url, storedReads, misses.rewrite).URL()
	client := relayRigClient(t, misses.url, bus.WithKeepInterval(backgroundReadsHeld))
	return expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax), options...), misses
}

func (r *expiryRig) saveSettled(t *testing.T, first, through uint64) {
	t.Helper()
	position := session.ExpirySettled{StreamID: r.streamID(t), FirstSequence: first, Sequence: through}
	if err := r.deps.known.UpdateExpiry(testwait.Context(t), r.sessionID, func(record *session.KnownSession, _ uint64) error {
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
		times  int
	}{
		{"by the cycle's first read", 0, 1},
		{"by the cycle's first two reads", 0, 2},
		{"inside a cycle", 1, 1},
		{"inside a cycle, before a message that its reads ahead have met", 2, 1},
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
			misses.add(missedRead{sequence: messages[row.missed], exact: true, asks: pastEveryMessage, times: row.times})
			if err := rig.walkAt(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
				t.Fatalf("the walk over the skipped message: %v", err)
			}
			misses.requireMet(t)
			rig.ageOut(t, messages[2])
			rig.sessionID = sessions[row.missed]
			rig.requireLoss(t, "after the skipped message expired unread", expiryReturn{}, messages[row.missed])
		})
	}
}

func TestAMessageThatExpiresBeforeAReadOfItIsPassedAsGone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		missed int
	}{{"before the cycle's first read", 0}, {"before the read that asks for it again", 2}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, misses := missedReadsRig(t)
			rig.join(t, expirySession)
			js, err := testnats.Connect(t, rig.url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream beside the listener's connection: %v", err)
			}
			lost, kept, later := rig.store(t, rig.inbox()), rig.storeBeside(t), rig.storeBeside(t)
			purge := func() {
				if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: lost + 1}); err != nil {
					t.Errorf("remove the message at %d before the walk's read of it: %v", lost, err)
				}
			}
			if row.missed > 0 {
				misses.add(missedRead{sequence: lost, exact: true, asks: pastEveryMessage, times: row.missed})
			}
			misses.add(missedRead{sequence: lost, exact: true, times: 1, before: purge})
			if err := rig.walkAt(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
				t.Fatalf("the walk over the message that expires before one of its reads: %v", err)
			}
			misses.requireMet(t)
			if place := rig.readPlace(t); place.Through != later || place.KnownFrom != kept {
				t.Errorf("the walk stands at %+v, want it through %d and known from %d, behind the message that expired unread at %d", place, later, kept, lost)
			}
			if lines := linesIn(rig.harness.logs.String(), expiryUnloadableLine, nil); len(lines) != 0 {
				t.Errorf("the walk named an expired message as one that the server cannot load: %v", lines)
			}
			rig.requireFront(t, "after the message expired unread", expiryReturn{resume: &rig.resume}, lost)
		})
	}
}

func TestTheWalkWaitsBeforeAMessageTheServerCannotLoad(t *testing.T) {
	t.Parallel()
	const warned = "the server holds a message that it cannot load, and does not remove by its age either: once the message is the stream's first one, the front stands still and mail that expires can go untold for every session, until another server with a good copy leads the stream or a purge goes through the message"
	for _, row := range []struct {
		name    string
		deletes bool
	}{{"behind a stored one", false}, {"behind a deleted one", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, misses := missedReadsRig(t)
			rig.join(t, expirySession)
			first, before := rig.storeBeside(t), rig.storeBeside(t)
			unreadable, last := rig.store(t, rig.inbox()), rig.storeBeside(t)
			if row.deletes {
				if err := rig.harness.client.JS().DeleteMsg(bus.Stream, before); err != nil {
					t.Fatalf("delete the message at %d: %v", before, err)
				}
			}
			misses.add(missedRead{sequence: unreadable, exact: true, asks: pastEveryMessage, times: math.MaxInt})
			walk := func(cycle int) error {
				return rig.walkAt(testwait.Context(t), time.Now().Add(walkedAge+time.Duration(cycle)*presenceInterval))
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
				if age := rig.leader().expiryPlaceAgeSeconds(); age == 0 {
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
	misses.add(missedRead{sequence: unreadable, exact: true, asks: pastEveryMessage, times: math.MaxInt})
	start := time.Now().Add(walkedAge)
	if err := rig.walkAt(ctx, start); !errors.Is(err, errExpiryUnreadable) {
		t.Fatalf("the walk to a message that the server cannot load: %v, want %v", err, errExpiryUnreadable)
	}
	for _, row := range []struct {
		name  string
		after time.Duration
		want  error
	}{{"beside the listener that walks", presenceInterval, nil}, {"once its lease has ended", expiryWalkLease + 10*time.Second, errExpiryUnreadable}} {
		restarted := newRelayRigUnownedOn(t, relayRigClient(t, misses.url, bus.WithKeepInterval(backgroundReadsHeld)), rig.url, relayPauseFirst, relayPauseMax)
		restarted.relays.clock = clocktest.New(start.Add(row.after))
		met := countOutcomes(restarted)
		again := unwalkedExpiryRigOn(t, restarted)
		if err := again.walkAt(ctx, start.Add(row.after)); !errors.Is(err, row.want) {
			t.Fatalf("the walk of a restarted listener %s: %v, want %v", row.name, err, row.want)
		}
		if age := seriesValue(t, met, expiryPlaceAgeMetric); age < walkedAge.Seconds() || age > (walkedAge+time.Hour).Seconds() {
			t.Errorf("a restarted listener %s, in front of a message about %s old, serves the place's age as %v seconds", row.name, walkedAge, age)
		}
	}
}

func TestTheWalkReadsTheListOfDeletedSequencesOnceForEachItLacks(t *testing.T) {
	t.Parallel()
	var lists atomic.Int64
	url := expiryURL(t)
	relayed := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream, func(request []byte) ([]byte, error) {
		if bytes.Contains(request, []byte("deleted_details")) {
			lists.Add(1)
		}
		return request, nil
	})
	rig := expiryRigOn(t, newRelayRigUnownedOn(t, relayRigClient(t, relayed.URL(), bus.WithKeepInterval(backgroundReadsHeld)), before(t, url, relayed.URL()), relayPauseFirst, relayPauseMax))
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

func TestTheWalkPassesAMissAsDeletedWhereTheListIsTooLongToRead(t *testing.T) {
	t.Parallel()
	const deleted = "notifications.team.expiry-unlisted-deleted"
	rig, misses := missedReadsRig(t)
	rig.join(t, expirySession)
	first := rig.storeBeside(t)
	storeExpiryReadAheadMail(t, rig, slices.Repeat([]string{deleted}, expiryDeletedListed+1))
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: deleted}); err != nil {
		t.Fatalf("delete more messages than the walk lists: %v", err)
	}
	before, unreadable, last := rig.storeBeside(t), rig.store(t, rig.inbox()), rig.storeBeside(t)
	rig.writePlace(t, func(walk *session.ExpiryWalk) { walk.Through = before })
	misses.add(missedRead{sequence: unreadable, exact: true, asks: pastEveryMessage, times: math.MaxInt})
	if err := rig.walkAt(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
		t.Fatalf("the walk over a miss that no list can judge: %v", err)
	}
	if place := rig.readPlace(t); place.Through != last || place.KnownFrom > first {
		t.Fatalf("the walk stands at %+v, want it through %d", place, last)
	}
	if lines := linesIn(rig.harness.logs.String(), expiryUnloadableLine, nil); len(lines) != 0 {
		t.Fatalf("the walk named a message that it cannot tell from a deleted one: %v", lines)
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

func TestMailThatExpiredBehindASettledMessageIsALossUnlessASavedPositionCoversIt(t *testing.T) {
	t.Parallel()
	done := func(times int) func(t *testing.T, rig *expiryRig, settled, _ uint64) {
		return func(t *testing.T, rig *expiryRig, settled, _ uint64) {
			for range times {
				_ = rig.relays.settleAnswered(rig.sessionID, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: settled})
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
			rig.leave(t)
			after := between
			if record := rig.readExpiry(t, rig.sessionID); record.Settles(rig.streamID(t), settled, between) {
				after = next
			}
			told := rig.requireLoss(t, "with the next message of the set gone unread", expiryReturn{}, after)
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
	_ = rig.relays.settleAnswered(rig.sessionID, session.ExpiryKey{StreamID: rig.streamID(t), Sequence: settled})
	rig.leave(t)
	back := expiryReturn{confirms: true}
	first := rig.comeBack(t, back)
	if first.key == nil {
		t.Fatalf("UNKNOWN: with what followed the settled message gone unread, the answer names no loss: %s", first.raw)
	}
	rig.requireNoLoss(t, "at its confirmation, with PRIV forbidden", back.confirming(first.key))
	access.makePublic(t, "PRIV")
	rig.takes(t)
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
			rig.awaitStartJudged(t)
			if late {
				var reached atomic.Bool
				streamID := rig.streamID(t)
				probe.set(func() {
					probe.beforeSend = func(_, key string) error {
						if key != rig.sessionID || !reached.CompareAndSwap(false, true) {
							return nil
						}
						return callbackStep(t, func(t testing.TB) {
							standIn.reply(frames[1], bus.RelayReplyDone)
							// Its acknowledgement waits for its own write, and that one for the write held here.
							testwait.Eventually(t, "the listener to take the second answer", func() bool {
								return rig.relays.answeredExpiry(rig.sessionID, streamID)(second)
							})
						})
					}
				})
			} else {
				standIn.reply(frames[1], bus.RelayReplyDone)
				testwait.Eventually(t, "the listener to acknowledge the second message", func() bool {
					info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
					return err == nil && info.NumAckPending == 1
				})
			}
			standIn.reply(frames[0], bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, rig.sessionID, second)
			probe.set(func() { probe.beforeSend = nil })
			rig.ageOut(t, second)
			rig.requireNoLoss(t, "after both messages were answered and expired", expiryReturn{})
		})
	}
}

func TestAFloorAnsweredOnceTheMessagesReadWasSentDoesNotShowItRead(t *testing.T) {
	t.Parallel()
	url := expiryURL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, proxy.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	rig := expiryRigOn(t, relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, proxy.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil))
	rig.join(t, expirySession, issueWild)
	rig.storeBeside(t)
	during, ahead := rig.store(t, "notifications.dispatch.issue.PUB.PUB-1.comment.created"), rig.store(t, privEvent)
	floor := proxy.Withhold(causeInfoSubject(fixedConsumerName(t, rig.sessionID)), "")
	t.Cleanup(floor.Release)
	wire := watchCauseWire(t, url, "_INBOX.>")
	ended, old := make(chan error, 1), rig.storedAt(t, during).Add(72*time.Hour-time.Second)
	go func() { ended <- rig.walkAt(testwait.Context(t), old) }()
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
	if order := rig.leader().expiry.floors[rig.sessionID].order; order != 3 {
		t.Fatalf("UNKNOWN: the floor was answered after %d reads by number, want the 3 that make its order that of the last message's read", order)
	}
	rig.comeBack(t, expiryReturn{topics: []string{issueWild}, confirms: true})
	if lost := expirySequences(rig.readExpiry(t, rig.sessionID).Lost); !slices.Equal(lost, []uint64{during, ahead}) {
		t.Fatalf("with a floor that moved past both messages as they expired, %s lost %v, want %v", rig.sessionID, lost, []uint64{during, ahead})
	}
}

func TestSourceRuleExpiryWalkOmitsRefusedCopies(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		for _, row := range []struct {
			name, subject, topic, source, origin string
			owedOff, owedOn                      bool
		}{
			{"forged-source", contracts.LegacyAgentSubject(expirySession), contracts.LegacyAgentSubject(expirySession), "dispatch", "", true, false},
			{"dispatch-hand-over", contracts.LegacyAgentSubject(expirySession), contracts.RoleTopicPrefix + passRole, "dispatch", passDispatchSends, true, true},
			{"mismatched-topic", "notifications.team.source-expiry", "notifications.team.somewhere-else", "agent", "", false, false},
			{"allowed", "notifications.team.source-expiry", "notifications.team.source-expiry", "agent", "", true, true},
		} {
			t.Run(fmt.Sprintf("%t/%s", on, row.name), func(t *testing.T) {
				t.Parallel()
				url := expiryURL(t)
				rig := expiryRigOn(t, newRelayRigUnownedOn(t, sourceRuleClient(t, url, on), url, relayPauseFirst, relayPauseMax))
				rig.join(t, expirySession, row.subject)
				item := listenerTestEnvelope(row.topic, "expiry-source-rule")
				item.Source = row.source
				sequence := sourceRuleStore(t, rig.harness.client, row.subject, item, row.origin)
				if err := rig.walkAt(testwait.Context(t), time.Now().Add(walkedAge)); err != nil {
					t.Fatalf("walk the publisher-source copy: %v", err)
				}
				var owed []uint64
				if on && row.owedOn || !on && row.owedOff {
					owed = append(owed, sequence)
				}
				rig.requireOwed(t, "after the walk past the copy", owed...)
			})
		}
	}
}
