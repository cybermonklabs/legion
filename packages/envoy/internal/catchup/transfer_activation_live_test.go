//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// activationsOf is the contexts among cs whose head names transfer transferID as its activation.
func activationsOf(r *rig, transferID string, cs ...*contextClient) []string {
	var activated []string
	for _, c := range cs {
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value != nil && h.Value.Registration.Transfer != nil && h.Value.Registration.Transfer.ID == transferID {
			activated = append(activated, c.ctx)
		}
	}
	return activated
}

// ordinaryRegistration fails t unless answer admits c's registration as ordinary: no transfer and no
// place in the answer or in the head, which follows betaTopic, the topic the request asked.
func ordinaryRegistration(t *testing.T, r *rig, c *contextClient, what string, answer registrationReply) {
	t.Helper()
	result := admitted(t, what, answer)
	h := r.writer.Head(c.sid, c.ctx)
	if result.Transfer != nil || result.Place != nil || h.Value == nil || h.Value.Registration.Transfer != nil || h.Value.Registration.Place != nil || h.Value.Registration.ID != result.Commit.Change {
		t.Fatalf("%s answered %+v and left the head %+v, want an ordinary registration in force", what, result, h)
	}
	if topics := r.headTopics(c.sid, c.ctx, h.Value.Follows); len(topics) != 1 || topics[0] != betaTopic {
		t.Fatalf("%s follows %v, want the topic it asked, %s", what, topics, betaTopic)
	}
}

// latchIs fails t unless session sid's slot record holds want as its activation latch, nil for
// none.
func latchIs(t *testing.T, r *rig, what, sid string, want *listenerwire.CatchupSlotLatch) {
	t.Helper()
	slots, revision := slotRecord(t, r, sid)
	if !reflect.DeepEqual(slots.Latch, want) {
		t.Errorf("%s: the slot record at %d holds the latch %+v, want %+v", what, revision, slots.Latch, want)
	}
}

// wroteNoTransferKey fails t when replica a published on any key of envoy_transfers, through any of
// its connections: catch-up only reads that bucket.
func wroteNoTransferKey(t *testing.T, a *replica) {
	t.Helper()
	for _, subject := range slices.Concat(a.subjects(t), a.pinnedSubjects(t)) {
		if strings.HasPrefix(subject, "$KV."+native.TransfersBucket+".") {
			t.Errorf("the replica published on %s, a key of %s, which catch-up only reads", subject, native.TransfersBucket)
		}
	}
}

// racingRegistration holds a registration, whose head subject is subject, until release closes: at
// its first topic text, before the slot record read its batch rests on, where texts is the prefix of
// its topic text keys' subjects, or else at its first batch, after that read; and counts its
// batches.
type racingRegistration struct {
	subject, texts string
	reached        chan struct{}
	release        chan struct{}
	batches        atomic.Int64
	atText         atomic.Bool
}

func (h *racingRegistration) wait(ctx context.Context) {
	close(h.reached)
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

func (h *racingRegistration) record(ctx context.Context, subject string) {
	if subject == h.subject && h.batches.Add(1) == 1 && h.texts == "" {
		h.wait(ctx)
	}
}

func (h *racingRegistration) bucket(ctx context.Context, subject string) {
	if h.texts != "" && strings.HasPrefix(subject, h.texts) && h.atText.CompareAndSwap(false, true) {
		h.wait(ctx)
	}
}

// Two registrations of one moved session, on two contexts, meet one open transfer. The second
// passes the transfer gate and reads the slot record before the first commits, and is held just
// before its batch until the first's activation, the head and the slot record's latch in one
// batch, has answered. The second's batch is conditional on the slot record's revision it read,
// which the first's batch moved, so the stream refuses it: the second decides again from fresh
// reads, finds the latch at the transfer's place, and registers as ordinary, and exactly one head
// holds the activation. It runs where the activation is the session's first slot write and where
// the session already holds a slot record. In a third run the second is held at its first topic
// text, before it reads the slot record its batch rests on: that read finds the first's latch, so
// it sends no batch as an activation, and registers as ordinary. In every run catch-up publishes
// nothing on a key of envoy_transfers.
func TestTwoContextsOfAMovedSessionActivateAnOpenTransferOnce(t *testing.T) {
	const firstWrite, slotted, beforeRead = "ses_activation_race", "ses_activation_race_slotted", "ses_activation_race_text"
	r := newRig(t, rigConfig{sessions: []string{firstWrite, slotted, beforeRead}})
	var held atomic.Pointer[racingRegistration]
	hooks := catchup.Hooks{
		RecordWriting: func(ctx context.Context, subject string) {
			if h := held.Load(); h != nil {
				h.record(ctx, subject)
			}
		},
		BucketWriting: func(ctx context.Context, subject string) {
			if h := held.Load(); h != nil {
				h.bucket(ctx, subject)
			}
		},
	}
	histories := catchuptest.NewHistories()
	a := r.start("a", 0, replicaConfig{histories: histories, hooks: hooks})
	for _, run := range []struct {
		name, sid string
		slotted   bool
		atText    bool
	}{
		{name: "the session's first slot write", sid: firstWrite},
		{name: "a session that holds a slot record", sid: slotted, slotted: true},
		{name: "held before the slot record read its batch rests on", sid: beforeRead, atText: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			r := r.on(t)
			g := &gate{t: t, r: r, a: a, histories: histories, sid: run.sid, keyState: native.TransferOpen}
			if run.slotted {
				histories.Set(run.sid, emptyHistory(catchup.ProfileNative))
				r.contextOf(1, run.sid, 2).registered(betaTopic)
				if slots, revision := slotRecord(t, r, run.sid); revision == 0 || len(slots.Slots) != 1 || slots.Latch != nil {
					t.Fatalf("the session's earlier registration left the slot record %+v at %d, want one entry and no latch", slots, revision)
				}
			}
			transferID := id.New()
			histories.Set(run.sid, moved(t, transferID))
			key := g.put(g.key(native.TransferOpen, transferID, ""))
			first, second := r.contextOf(1, run.sid, 0), r.contextOf(1, run.sid, 1)
			hold := &racingRegistration{subject: second.contextSubject(), reached: make(chan struct{}), release: make(chan struct{})}
			if run.atText {
				ckey, err := native.ContextCkey(second.sid, second.ctx)
				if err != nil {
					t.Fatal(err)
				}
				hold.texts = "$KV." + native.ContextRecordsBucket + "." + ckey + "." + native.ContextTopicKeyToken + "."
			}
			held.Store(hold)
			t.Cleanup(func() { held.CompareAndSwap(hold, nil) })

			request := second.registerRequest(betaTopic)
			challenge := challenged(t, "the second context's registration", second.registerWith(request))
			request = acknowledging(request, challenge.Challenge)
			answers := askContextAsync[listenerwire.CatchupRegisterResult](second, listenerwire.CatchupVerbRegister, encode(t, request))
			testwait.Receive(t, "the second context's acknowledged registration to reach its hold", hold.reached)
			answer, _ := first.admit(first.registerRequest(betaTopic))
			g.activation(first, answer, key)
			close(hold.release)

			got := testwait.Receive(t, "the second context's acknowledged registration", answers)
			if got.err != nil {
				t.Fatalf("the second context's acknowledged registration: %v", got.err)
			}
			if got.answer.Result != nil && got.answer.Result.Transfer != nil {
				raw, _ := json.Marshal(got.answer.Result)
				t.Fatalf("the second context's registration, held until the first's activation, answered %s, activating transfer %s again", raw, transferID)
			}
			for range acknowledgementRounds {
				if got.answer.Challenge == nil {
					break
				}
				request = acknowledging(request, got.answer.Challenge.Challenge)
				got.answer = second.registerWith(request)
			}
			ordinaryRegistration(t, r, second, "the second context's registration", got.answer)
			if batches := hold.batches.Load(); !run.atText && batches < 2 {
				t.Errorf("the second context's registration sent %d batches, want its batch the stream refused and the ordinary one after it", batches)
			}
			if activated := activationsOf(r, transferID, first, second); len(activated) != 1 || activated[0] != first.ctx {
				t.Fatalf("the contexts %v hold the activation of transfer %s, want the first, %s, alone", activated, transferID, first.ctx)
			}
			latchIs(t, r, "after both registrations", run.sid, &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: moved(t, transferID).NewestMove.Place})
			wroteNoTransferKey(t, a)
		})
	}
}

// An activation reads no other head before its batch. The session's earlier context holds an old
// idle head that names the open transfer as its activation, test-written with no slot record, and
// whose records have left ENVOY_NOTIFICATIONS, so no read proves its landing and only a sync would.
// A registration of a new context under that transfer decides from the slot record, which holds no
// latch, so it activates the transfer: on its pinned connection, after its last read of the slot
// record before its batch, it publishes no write, no h.sync among them, until that batch, which it
// sends once; the idle head keeps its revision.
func TestAnActivationReadsNoOtherHeadBeforeItsBatch(t *testing.T) {
	const sid = "ses_activation_idle_head"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	histories := catchuptest.NewHistories()
	a := r.start("a", 0, replicaConfig{histories: histories})
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(sid, moved(t, transferID))
	key := g.put(g.key(native.TransferOpen, transferID, ""))
	idle := r.contextOf(1, sid, 0)
	r.writer.ContextRecordAt(listenerwire.CatchupContextRecord{
		SessionID:       sid,
		ContextID:       idle.ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          newChangeID(),
		Scope:           idle.scope,
		Projects:        idle.projects,
		Topics:          []string{alphaTopic, gammaTopic},
		MailboxStreamID: r.writer.MailboxIdentity(),
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
		Transfer:        &listenerwire.CatchupHeadTransfer{ID: key.TransferID, Start: key.Commit.Start},
	}, key.Commit.Transition.Place)
	before := r.writer.Head(idle.sid, idle.ctx)
	resolutionState{expireThrough: r.writer.Landed(idle.sid, idle.ctx, before.Revision)}.expireRecords(t, r)
	if records := r.writer.Records(idle.sid, idle.ctx); len(records) != 0 {
		t.Fatalf("the idle head keeps %d records in %s, want none", len(records), bus.Stream)
	}
	slots := slotSubject(t, sid)
	// Each read of the slot record, by how many publishes the pinned connection had sent before it:
	// every publish it sent before had been answered, so the proxy had read it.
	reads := &recorder[int]{}
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == slots && read.Seq == 0 {
			reads.add(len(a.pinnedSubjects(t)))
		}
		return leader()
	})
	published := len(a.pinnedSubjects(t))

	c, answer := g.register(1, nil)
	g.activation(c, answer, key)
	all := a.pinnedSubjects(t)
	batch, batches := -1, 0
	for i := published; i < len(all); i++ {
		if all[i] == slots {
			batch, batches = i, batches+1
		}
	}
	if batches != 1 {
		t.Fatalf("the activation published %d batches on %s, want its one batch on its first attempt", batches, slots)
	}
	read := -1
	for _, at := range reads.all() {
		if at <= batch {
			read = at
		}
	}
	if read < 0 {
		t.Fatalf("the activation read no slot record before its batch")
	}
	var writes []string
	for _, subject := range all[read:batch] {
		if strings.HasPrefix(subject, "$KV.") {
			writes = append(writes, subject)
		}
	}
	if len(writes) != 0 {
		t.Errorf("the activation published the writes %v between its read of the slot record and its batch, want none: no sync and no other write", writes)
	}
	if after := r.writer.Head(idle.sid, idle.ctx); after.Revision != before.Revision {
		t.Errorf("the activation moved the idle head from revision %d to %d, want it untouched", before.Revision, after.Revision)
	}
	latchIs(t, r, "the activation", sid, &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: moved(t, transferID).NewestMove.Place})
}

// Case (33)'s sixth run. A context activates the session's open transfer and retires while the key
// is still open, and the session's next registration is ordinary and binds no transfer. Once the key
// reads activated, a registration is ordinary, and a later one whose read of the transfer key the
// store seam answers with the earlier open state is ordinary too: the latch, at the transfer's
// place, still stands after the read of activated. After a move back to legacy and a second forward
// move, under a newer transfer at a higher place, one registration activates that transfer and the
// next is ordinary.
func TestAStaleOpenReadAtOrBelowTheLatchBindsNothing(t *testing.T) {
	const sid = "ses_stale_open_latch"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	histories := catchuptest.NewHistories()
	a := r.start("a", 0, replicaConfig{histories: histories, env: []string{catchup.ContextCapSetting + "=8"}})
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(sid, moved(t, transferID))
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: moved(t, transferID).NewestMove.Place}
	activated, answer := g.register(0, nil)
	g.activation(activated, answer, open)
	activated.retired()
	afterRetirement, answer := g.register(1, nil)
	g.ordinary(afterRetirement, answer)

	keySubject, err := native.TransferKeySubject(sid)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), "KV_"+native.TransfersBucket, keySubject)
	if err != nil {
		t.Fatalf("read the open transfer key: %v", err)
	}
	g.keyState = native.TransferActivated
	g.put(g.key(native.TransferActivated, transferID, ""))
	underActivated, answer := g.register(2, nil)
	g.ordinary(underActivated, answer)
	latchIs(t, r, "the registration that read the transfer activated", sid, latch)

	var staleReads atomic.Int64
	restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == "KV_"+native.TransfersBucket && read.Subject == keySubject && read.Seq == 0 {
			staleReads.Add(1)
			return stale, nil
		}
		return leader()
	})
	staleOpen, answer := g.register(3, nil)
	restore()
	if staleReads.Load() == 0 {
		t.Fatal("the registration read no transfer key")
	}
	g.ordinary(staleOpen, answer)
	latchIs(t, r, "the registration that read the earlier open state", sid, latch)

	histories.Set(sid, movedBack(t, transferID))
	back, answer := g.register(4, nil)
	g.refused(back, answer, listenerwire.CatchupRefusalTransferPending)
	newer := id.New()
	forward := transition(catchup.ProfileNative, 9, moveReason(t, newer))
	histories.Set(sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: forward, NewestMove: forward})
	g.keyState = native.TransferOpen
	newerKey := g.put(g.key(native.TransferOpen, newer, ""))
	again, answer := g.register(5, nil)
	g.activation(again, answer, newerKey)
	next, answer := g.register(6, nil)
	g.ordinary(next, answer)
	contexts := []*contextClient{activated, afterRetirement, underActivated, staleOpen, back, again, next}
	if bound := activationsOf(r, transferID, contexts...); len(bound) != 1 || bound[0] != activated.ctx {
		t.Errorf("the contexts %v hold the activation of transfer %s, want the first, %s, alone", bound, transferID, activated.ctx)
	}
	if bound := activationsOf(r, newer, contexts...); len(bound) != 1 || bound[0] != again.ctx {
		t.Errorf("the contexts %v hold the activation of transfer %s, want %s alone", bound, newer, again.ctx)
	}
	latchIs(t, r, "after the second forward move", sid, &listenerwire.CatchupSlotLatch{Transfer: newer, Place: forward.Place})
}

func TestAStaleOpenReadAfterTheSessionsLastHeadIsCollectedStaysOrdinary(t *testing.T) {
	r := newRig(t, rigConfig{})
	config := r.streamInfo(transfersKV).Config
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	config.Metadata[bus.StreamIDMetadataKey] = id.New()
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	clock := &collectionClock{}
	histories := catchuptest.NewHistories()
	operator := &bus.Client{Conn: r.operator}
	subject := slotSubject(t, rigSession)
	sends := &recorder[bus.ConditionalSend]{}
	hooks := catchup.Hooks{ClientDialed: func(client *bus.Client) {
		client.RecordConditionalSendsForTest(func(send bus.ConditionalSend) {
			if send.Stream == catchuptest.ContextRecordsStream && send.Subject == subject {
				sends.add(send)
			}
		})
	}}
	a := r.start("a", 0, replicaConfig{now: clock.now, histories: histories, hooks: hooks})
	g := &gate{t: t, r: r, a: a, histories: histories, sid: rigSession, keyState: native.TransferOpen}
	transferID := id.New()
	history := moved(t, transferID)
	histories.Set(rigSession, history)
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	c, firstAnswer := g.register(0, nil)
	first := g.activation(c, firstAnswer, open)
	firstStored := c.recordAt(first.Commit.Seq)
	if firstStored.record.Registration.ID != first.Commit.Change || firstStored.record.Change.ID != first.Commit.Change || firstStored.record.Change.Kind != listenerwire.CatchupChangeRegistration {
		t.Fatalf("the first activation answered %s but stored %s, want the same committed registration", jsonText(t, firstAnswer), jsonText(t, firstStored.record))
	}
	t.Logf("latch-trace first-registration session=%s context=%s subject=%s answer=%s source_sequence=%d bucket_revision=%d stored=%s",
		c.sid, c.ctx, c.contextSubject(), jsonText(t, firstAnswer), firstStored.seq, firstStored.revision, jsonText(t, firstStored.record))
	keySubject, err := native.TransferKeySubject(c.sid)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := operator.LastBySubject(testnats.Context(t), transfersKV, keySubject)
	if err != nil {
		t.Fatal(err)
	}
	savedOpen, err := native.DecodeTransfer(stale.Data)
	if err != nil || savedOpen.State != native.TransferOpen || savedOpen.SessionID != c.sid || savedOpen.TransferID != transferID || savedOpen.Commit == nil || savedOpen.Commit.Transition.Place != history.NewestMove.Place {
		t.Fatalf("the saved open transfer at %d is %+v, error %v; want this session's matching open transfer", stale.Sequence, savedOpen, err)
	}
	c.retired()
	landedHead(t, r, c)
	g.keyState = native.TransferActivated
	g.put(g.key(native.TransferActivated, transferID, ""))
	latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: history.NewestMove.Place}
	observeSlot := func(ctx context.Context, checkpoint string) (bus.SubjectMessage, bool) {
		t.Helper()
		msg, err := operator.LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
		if errors.Is(err, bus.ErrNoMessage) {
			t.Errorf("latch-trace slot checkpoint=%q subject=%s present=false deletion_proven=false; want the retained latch", checkpoint, subject)
			return bus.SubjectMessage{}, false
		}
		if err != nil {
			t.Fatalf("read the slot record %s at %s: %v", subject, checkpoint, err)
		}
		operation := headerValueOf(msg.Header, "KV-Operation")
		t.Logf("latch-trace slot checkpoint=%q subject=%s present=true operation=%q revision=%d stored_at=%s headers=%s",
			checkpoint, msg.Subject, operation, msg.Sequence, msg.Time.Format(time.RFC3339Nano), jsonText(t, msg.Header))
		if operation == "DEL" || operation == "PURGE" {
			t.Errorf("the slot record at %s holds a %s marker at %d with headers %s; want the retained latch", checkpoint, operation, msg.Sequence, jsonText(t, msg.Header))
			return msg, false
		}
		if operation != "" {
			t.Errorf("the slot record at %s, revision %d, has unknown operation %q; it is neither a put nor deletion evidence", checkpoint, msg.Sequence, operation)
			return msg, false
		}
		slots, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](msg.Data)
		if err != nil {
			t.Errorf("the slot put at %s, revision %d, does not decode: %v; it is not deletion evidence", checkpoint, msg.Sequence, err)
			return msg, false
		}
		matching := reflect.DeepEqual(slots.Latch, latch) && len(slots.Slots) == 0
		t.Logf("latch-trace slot-put checkpoint=%q revision=%d matching_latch=%t slots=%s", checkpoint, msg.Sequence, matching, jsonText(t, slots))
		if !matching {
			t.Errorf("the slot put at %s, revision %d, holds %s; want latch %s and zero slot entries", checkpoint, msg.Sequence, jsonText(t, slots), jsonText(t, latch))
		}
		return msg, matching
	}
	activatedReads := &recorder[bus.SubjectMessage]{}
	restoreActivated := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err == nil && read.Stream == transfersKV && read.Subject == keySubject && read.Seq == 0 {
			key, err := native.DecodeTransfer(msg.Data)
			if err != nil {
				return bus.SubjectMessage{}, err
			}
			if key.State == native.TransferActivated && key.SessionID == c.sid && key.TransferID == transferID && key.Commit != nil && key.Commit.Transition.Place == latch.Place {
				activatedReads.add(msg)
				t.Logf("latch-trace activated-read subject=%s revision=%d stored_at=%s headers=%s answer=%s",
					msg.Subject, msg.Sequence, msg.Time.Format(time.RFC3339Nano), jsonText(t, msg.Header), jsonText(t, key))
			}
		}
		return msg, err
	})
	collector := passCollector(a)
	type slotDeleteObservation struct {
		message        bus.SubjectMessage
		matching       bool
		activatedReads int
		sends          int
	}
	deleting := &recorder[slotDeleteObservation]{}
	catchup.SetCollectorDeletesForTest(collector, func(ctx context.Context, deletingSubject string) {
		if deletingSubject != subject {
			return
		}
		msg, matching := observeSlot(ctx, "before the collector sends the slot delete")
		reads := len(activatedReads.all())
		deleting.add(slotDeleteObservation{message: msg, matching: matching, activatedReads: reads, sends: len(sends.all())})
		t.Logf("latch-trace delete-attempt subject=%s revision=%d matching_latch=%t activated_reads=%d",
			subject, msg.Sequence, matching, reads)
		if !matching || reads == 0 {
			t.Error("the slot delete attempt lacks a matching retained latch or a preceding matching activated read")
		}
	})
	deletionObserved := false
	afterPass := func(checkpoint string) {
		t.Helper()
		msg, _ := observeSlot(testnats.Context(t), checkpoint)
		if headerValueOf(msg.Header, "KV-Operation") != "DEL" {
			return
		}
		sent := sends.all()
		for _, before := range deleting.all() {
			if !before.matching || before.activatedReads == 0 || msg.Sequence <= before.message.Sequence ||
				headerValueOf(msg.Header, jetstream.ExpectedLastSubjSeqHeader) != strconv.FormatUint(before.message.Sequence, 10) {
				continue
			}
			for _, send := range sent[before.sends:] {
				if send.Expects != subject || send.Expected != before.message.Sequence {
					continue
				}
				if msg.Time.IsZero() || headerValueOf(msg.Header, "Nats-TTL") != "72h" {
					t.Errorf("the slot DEL at %d has stored time %s and headers %s, want an actual stored 72h marker", msg.Sequence, msg.Time, jsonText(t, msg.Header))
					return
				}
				deletionObserved = true
				t.Logf("latch-trace slot-deleted checkpoint=%q subject=%s prior_revision=%d prior_latch=%s conditional_revision=%d send_expects=%s sent_at=%s connection=%d rests=%s revision=%d stored_at=%s headers=%s",
					checkpoint, subject, before.message.Sequence, jsonText(t, latch), send.Expected, send.Expects, send.Sent.Format(time.RFC3339Nano), send.Conn, jsonText(t, send.Rests), msg.Sequence, msg.Time.Format(time.RFC3339Nano), jsonText(t, msg.Header))
				return
			}
		}
		t.Error("the actual slot DEL lacks matching pre-delete latch and conditional-send evidence")
	}
	monotonic := time.Now()
	catchup.SetCollectorClockForTest(collector, func() time.Time { return monotonic })
	clock.advance(73 * time.Hour)
	collectionPass(t, collector)
	headMarked(t, r, c.ctx)
	afterPass("after collection of the session's last head")
	monotonic = monotonic.Add(2 * time.Hour)
	clock.advance(2 * time.Hour)
	collectionPass(t, collector)
	restoreActivated()
	if len(activatedReads.all()) == 0 {
		t.Fatal("the collector never read the matching activated transfer before the stale-open registration")
	}
	afterPass("after another pass still reads activated")
	var staleReads atomic.Int64
	restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == transfersKV && read.Subject == keySubject && read.Seq == 0 {
			staleReads.Add(1)
			t.Logf("latch-trace saved-open-served subject=%s revision=%d stored_at=%s headers=%s answer=%s slot_deletion_observed=%t",
				stale.Subject, stale.Sequence, stale.Time.Format(time.RFC3339Nano), jsonText(t, stale.Header), jsonText(t, savedOpen), deletionObserved)
			return stale, nil
		}
		return leader()
	})
	next, answer := g.register(1, nil)
	restore()
	t.Logf("latch-trace second-answer session=%s context=%s answer=%s saved_open_reads=%d", next.sid, next.ctx, jsonText(t, answer), staleReads.Load())
	if staleReads.Load() == 0 {
		t.Fatal("the registration read no earlier open transfer")
	}
	if second := answer.Result; second != nil {
		secondStored := next.recordAt(second.Commit.Seq)
		t.Logf("latch-trace second-registration session=%s context=%s subject=%s source_sequence=%d bucket_revision=%d stored=%s",
			next.sid, next.ctx, next.contextSubject(), secondStored.seq, secondStored.revision, jsonText(t, secondStored.record))
		if second.Transfer != nil || second.Place != nil || secondStored.record.Registration.Transfer != nil || secondStored.record.Registration.Place != nil {
			repeated := first.Transfer != nil && first.Transfer.ID == transferID && at(first.Place, latch.Place) &&
				reflect.DeepEqual(firstStored.record.Registration.Transfer, first.Transfer) && at(firstStored.record.Registration.Place, latch.Place) &&
				reflect.DeepEqual(second.Transfer, first.Transfer) && at(second.Place, latch.Place) &&
				reflect.DeepEqual(secondStored.record.Registration.Transfer, firstStored.record.Registration.Transfer) && at(secondStored.record.Registration.Place, latch.Place) &&
				next.sid == c.sid && next.ctx != c.ctx && second.Commit.Change != first.Commit.Change &&
				secondStored.record.Registration.ID == second.Commit.Change && secondStored.record.Change.ID == second.Commit.Change &&
				secondStored.record.Change.Kind == listenerwire.CatchupChangeRegistration && secondStored.seq != firstStored.seq &&
				secondStored.revision != firstStored.revision && !sameCommit(second.Commit, first.Commit)
			t.Logf("latch-trace repeated-binding same_transfer_place_distinct_context_change_commit=%t complete_trace=%t first_context=%s second_context=%s first_answer=%s second_answer=%s first_stored=%s second_stored=%s",
				repeated, repeated && deletionObserved, c.ctx, next.ctx, jsonText(t, firstAnswer), jsonText(t, answer), jsonText(t, firstStored.record), jsonText(t, secondStored.record))
			if !repeated || !deletionObserved {
				t.Error("the stale-open registration is not ordinary, but the complete activated-read, matching-latch delete, stored DEL and distinct repeated-binding trace is not established")
			}
		}
	}
	g.ordinary(next, answer)
	latchIs(t, r, "after the stale-open ordinary registration", c.sid, latch)
}

// The gate reads the transfer key, the listing of its topic keys and each topic key in answers that
// name one last sequence of envoy_transfers, read before and after them. A new context's
// acknowledged registration writes its creation record, its step 1 and its batch in the attempt
// whose gate reads the transfer, and the transfer key turns activated after that gate read it open,
// while it reads a topic key: the gate reads them all again, and the registration is ordinary under
// activated, with no activation; since the slot record holds no latch, its batch writes the latch
// back from the activated key, at the key's place, and counts it once
// (catchup.TransferLatchWrittenBackSeries).
func TestAnActivationReadsTransferKeysAtOneLastSequence(t *testing.T) {
	const sid = "ses_transfer_one_sequence"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	a, histories, _ := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(sid, moved(t, transferID))
	g.put(g.key(native.TransferOpen, transferID, ""))
	digest, err := native.TopicDigest(gammaTopic)
	if err != nil {
		t.Fatal(err)
	}
	topicSubject, err := native.TransferTopicKeySubject(sid, transferID, digest)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.TransferKey(sid)
	if err != nil {
		t.Fatal(err)
	}
	activated, err := native.EncodeTransfer(g.key(native.TransferActivated, transferID, ""))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	transfers, err := r.js.KeyValue(ctx, native.TransfersBucket)
	if err != nil {
		t.Fatal(err)
	}
	var armed, wrote atomic.Bool
	var failed atomic.Pointer[error]
	restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == "KV_"+native.TransfersBucket && read.Subject == topicSubject && read.Seq == 0 && armed.Load() && wrote.CompareAndSwap(false, true) {
			if _, err := transfers.Put(ctx, key, activated); err != nil {
				failed.Store(&err)
			}
		}
		return leader()
	})
	c := r.contextOf(1, sid, 0)
	request := c.registerRequest(betaTopic)
	challenge := challenged(t, "the registration of a new context", c.registerWith(request))
	g.cut[0], g.bucket = r.writer.MailboxTail(), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	armed.Store(true)
	answer := c.registerWith(acknowledging(request, challenge.Challenge))
	g.cut[1] = r.writer.MailboxTail()
	restore()
	if err := failed.Load(); err != nil {
		t.Fatalf("store the transfer key activated during the gate's reads: %v", *err)
	}
	if !wrote.Load() {
		raw, _ := json.Marshal(answer)
		t.Fatalf("the registration, answered %s, read no topic key of the transfer", raw)
	}
	g.ordinary(c, answer)
	if bound := activationsOf(r, transferID, c); len(bound) != 0 {
		t.Errorf("the contexts %v hold the activation of transfer %s, want none", bound, transferID)
	}
	latchIs(t, r, "the registration under activated", sid, &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: 7})
	if n := counter(t, a.service, catchup.TransferLatchWrittenBackSeries); n != 1 {
		t.Errorf("the registration under activated counted %d latch write-backs, want one", n)
	}
}

// A registered context of a moved session registers again, for betaTopic, after the session moved
// again to a newer open transfer. Its first attempt stores the newer transfer's topics, and its next
// is held just before its batch, while a new context activates that transfer. The held batch is
// refused, since the activation moved the slot record, and the next attempt finds the latch, so the
// registration is ordinary: its step 1 runs again for the topic it asked, whose text its head then
// names.
func TestARegisteredContextThatLosesAnActivationStoresTheTopicItAsked(t *testing.T) {
	const sid = "ses_activation_race_again"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	subject, err := native.ContextSubject(sid, contextIDOf(t, sid, 1))
	if err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	reached, release := make(chan struct{}), make(chan struct{})
	hooks := catchup.Hooks{RecordWriting: func(ctx context.Context, written string) {
		if written != subject || !armed.CompareAndSwap(true, false) {
			return
		}
		close(reached)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}}
	histories := catchuptest.NewHistories()
	a := r.start("a", 0, replicaConfig{histories: histories, hooks: hooks})
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	earlier := id.New()
	histories.Set(sid, moved(t, earlier))
	earlierKey := g.put(g.key(native.TransferOpen, earlier, ""))
	second, answer := g.register(1, nil)
	g.activation(second, answer, earlierKey)
	newer := id.New()
	move := transition(catchup.ProfileNative, 9, moveReason(t, newer))
	histories.Set(sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move})
	key := g.put(g.key(native.TransferOpen, newer, ""))

	armed.Store(true)
	answers := askContextAsync[listenerwire.CatchupRegisterResult](second, listenerwire.CatchupVerbRegister, encode(t, second.registerRequest(betaTopic)))
	testwait.Receive(t, "the second context's registration to reach its commit", reached)
	first := r.contextOf(1, sid, 0)
	answer, _ = first.admit(first.registerRequest(betaTopic))
	g.activation(first, answer, key)
	close(release)

	got := testwait.Receive(t, "the second context's registration", answers)
	if got.err != nil {
		t.Fatalf("the second context's registration: %v", got.err)
	}
	ordinaryRegistration(t, r, second, "the second context's registration after the first activated the newer transfer", got.answer)
	if activated := activationsOf(r, newer, first, second); len(activated) != 1 || activated[0] != first.ctx {
		t.Fatalf("the contexts %v hold the activation of transfer %s, want the first, %s, alone", activated, newer, first.ctx)
	}
}

// The activation follows the subjects of the transfer's topic keys, which the gate lists from the
// bucket's subject index and then reads one by one. A listed key whose read answers "no message"
// proves no topic gone, whether the leader's index still lists it, as a load error leaves it, or
// no longer lists it, as a purge after the listing leaves it: a transfer's topic keys are written
// before it opens, so the registration answers unavailable and writes nothing, and once the key
// reads again the activation follows every topic.
func TestAnActivationWhoseTopicKeyReadAnswersNoMessageIsUnavailable(t *testing.T) {
	const listed, unlisted = "ses_absent_topic_key", "ses_unlisted_topic_key"
	r := newRig(t, rigConfig{sessions: []string{listed, unlisted}})
	a, histories, _ := startGate(r)
	for _, row := range []struct {
		name, sid string
		// miss answers the gate's read of the gamma topic key, given the subject and the leader.
		miss func(t *testing.T, subject string) bus.StreamReadAnswer
	}{
		{name: "the index lists the key", sid: listed, miss: func(t *testing.T, subject string) bus.StreamReadAnswer {
			return func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == "KV_"+native.TransfersBucket && read.Subject == subject {
					return bus.SubjectMessage{}, bus.ErrNoMessage
				}
				return leader()
			}
		}},
		{name: "the index no longer lists the key", sid: unlisted, miss: func(t *testing.T, subject string) bus.StreamReadAnswer {
			ctx := testnats.Context(t)
			transfers, err := r.js.Stream(ctx, "KV_"+native.TransfersBucket)
			if err != nil {
				t.Fatal(err)
			}
			var purged atomic.Bool
			return func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream != "KV_"+native.TransfersBucket || read.Subject != subject {
					return leader()
				}
				if purged.CompareAndSwap(false, true) {
					if err := transfers.Purge(ctx, jetstream.WithPurgeSubject(subject)); err != nil {
						return bus.SubjectMessage{}, err
					}
				}
				return bus.SubjectMessage{}, bus.ErrNoMessage
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			g := &gate{t: t, r: r.on(t), a: a, histories: histories, sid: row.sid, keyState: native.TransferOpen}
			transferID := id.New()
			histories.Set(row.sid, moved(t, transferID))
			key := g.put(g.key(native.TransferOpen, transferID, ""))
			topic, err := native.TopicDigest(gammaTopic)
			if err != nil {
				t.Fatal(err)
			}
			subject, err := native.TransferTopicKeySubject(row.sid, transferID, topic)
			if err != nil {
				t.Fatal(err)
			}
			var reads atomic.Int64
			miss := row.miss(t, subject)
			restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == "KV_"+native.TransfersBucket && read.Subject == subject {
					reads.Add(1)
				}
				return miss(read, leader)
			})
			c, answer := g.register(0, nil)
			restore()
			if reads.Load() == 0 {
				t.Fatalf("the registration, answered %+v, read no topic key of the transfer", answer)
			}
			g.refused(c, answer, listenerwire.CatchupRefusalUnavailable)
			key = g.put(key)
			c, answer = g.register(0, nil)
			g.activation(c, answer, key)
		})
	}
}

// A registration's answer takes its first watermark from the session's earlier contexts, which it
// finds by listing the session's head keys and reading each by last-by-subject. A read of a listed
// head that answers "no message" proves no head absent: it is read again, so a single miss of the
// first context's head, which holds its activation, leaves the second context's registration the
// first context's watermark. Where the read again misses too, the registration answers unavailable
// with its retry, rather than a first watermark that leaves out the first context's watermark, and
// once the head reads again its retry under the same change is ordinary and answers that watermark.
func TestARegistrationWhoseSessionHeadsReadAnswersNoMessageIsUnavailable(t *testing.T) {
	for _, run := range []struct {
		name   string
		misses int64
	}{{"a miss read again", 1}, {"a miss read again that misses", 2}} {
		t.Run(run.name, func(t *testing.T) {
			const sid = "ses_absent_session_head"
			r := newRig(t, rigConfig{sessions: []string{sid}})
			a, histories, _ := startGate(r)
			g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
			transferID := id.New()
			histories.Set(sid, moved(t, transferID))
			key := g.put(g.key(native.TransferOpen, transferID, ""))
			first, answer := g.register(0, nil)
			g.activation(first, answer, key)
			mark := watermarkRow{t: t, r: r, sid: sid}.mark(first)
			r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: newContext()})

			second := r.contextOf(1, sid, 1)
			request := second.registerRequest(betaTopic)
			request = acknowledging(request, challenged(t, "the second registration", second.registerWith(request)).Challenge)
			head := catchuptest.HeadKey(t, sid, first.ctx)
			var reads atomic.Int64
			missed, restore := missPinnedReads(t, a, func(read bus.StreamRead) bool {
				return read.Stream == catchuptest.ContextRecordsStream && read.Subject == head && read.Seq == 0 && reads.Add(1) <= run.misses
			})
			answer = second.registerWith(request)
			restore()
			if missed.Load() != run.misses {
				t.Fatalf("the second registration, answered %+v, missed %d reads of the first context's head, want %d", answer, missed.Load(), run.misses)
			}
			if run.misses == 2 {
				if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
					raw, _ := json.Marshal(answer)
					t.Errorf("the second registration whose reads of the first context's head missed twice answered %s, want unavailable with retry_after_ms %d", raw, listenerwire.CatchupUnavailableRetryAfterMs)
				}
				answer = second.registerWith(retryOf(request))
			}
			ordinaryRegistration(t, r, second, "the second registration once the head reads again", answer)
			if result := answer.Result; result.AccountedSeq != mark.TailSeq || !result.AccountedAt.Equal(mark.TailAt) {
				t.Errorf("the second registration answered the first watermark %d at %s, want the first context's, %d at %s", result.AccountedSeq, result.AccountedAt, mark.TailSeq, mark.TailAt)
			}
			if activated := activationsOf(r, transferID, first, second); len(activated) != 1 || activated[0] != first.ctx {
				t.Errorf("the contexts %v hold the activation of transfer %s, want the first, %s, alone", activated, transferID, first.ctx)
			}
		})
	}
}

// An activation answers its transfer's place in the session's chain, whatever a restore put back: T1
// stands at 10, a move back to legacy at 15 and T2 at 20. The answer, the head and the latch of each
// activation name that place (gate.activation).
func TestAnActivationAnswersTheChainsPlaceOfItsTransfer(t *testing.T) {
	// The activation's answer is lost, and its retry under the same change id answers the same place.
	t.Run("a retry of T1's activation", func(t *testing.T) {
		m := newMovedTwice(t)
		m.chain.toNative(m.t1, 10)
		key := m.opens(m.t1)
		c := m.g.r.contextOf(1, rigSession, 0)
		lost, request := c.admit(c.registerRequest(betaTopic))
		first := m.g.activation(c, lost, key)
		again := m.g.activation(c, c.registerWith(retryOf(request)), key)
		if !at(first.Place, 10) || !at(again.Place, 10) || !sameCommit(again.Commit, first.Commit) {
			t.Errorf("T1's activation answered place %s and its retry %s, want 10 twice for one commit", jsonText(t, first.Place), jsonText(t, again.Place))
		}
	})
	// Both buckets go back to before the activation, so no latch is held and T1's key is open again.
	t.Run("T1 again after both buckets went back", func(t *testing.T) {
		m := newMovedTwice(t)
		r := m.g.r
		m.chain.toNative(m.t1, 10)
		key := m.opens(m.t1)
		bucket, transfers := snapshotBucket(t, r), snapshotTransfers(t, r)
		c0, first := m.activates(0, key)
		m.settles(m.t1)
		restoreBucketFrom(t, r, c0, bucket)
		restoreTransfersFrom(t, r, transfers)
		landSync(t, r)
		latchIs(t, r, "the restores", rigSession, nil)
		_, again := m.activates(1, key)
		if !at(first.Place, 10) || !at(again.Place, 10) {
			t.Errorf("T1's activations answered places %s and %s, want 10 twice", jsonText(t, first.Place), jsonText(t, again.Place))
		}
	})
	// envoy_context_records goes back to between the activations, so the latch names T1 at 10, and
	// envoy_transfers to T2's open key.
	t.Run("T2 again beside T1's latch", func(t *testing.T) {
		m := newMovedTwice(t)
		r := m.g.r
		c0, _ := m.movesToT1()
		bucket := snapshotBucket(t, r)
		key := m.movesToT2()
		transfers := snapshotTransfers(t, r)
		c1, first := m.activates(1, key)
		m.settles(m.t2)
		restoreBucketFrom(t, r, c0, bucket, c1)
		restoreTransfersFrom(t, r, transfers)
		landSync(t, r)
		latchIs(t, r, "the restores", rigSession, &listenerwire.CatchupSlotLatch{Transfer: m.t1, Place: 10})
		_, again := m.activates(2, key)
		if !at(first.Place, 20) || !at(again.Place, 20) {
			t.Errorf("T2's activations answered places %s and %s, want 20 twice", jsonText(t, first.Place), jsonText(t, again.Place))
		}
	})
}
