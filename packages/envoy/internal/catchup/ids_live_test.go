//go:build natslive

package catchup_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// derivedIDs are the Nats-Msg-Id values a writer that derives a record's id from what the record
// names would set for a context record of kind, of session sid's context ctx, stored by the change
// change: each is known to the session that sends the request, so a session can store a message
// under it first.
func derivedIDs(t *testing.T, sid, ctx string, kind listenerwire.CatchupContextRecordKind, change string) []string {
	t.Helper()
	subject, err := native.ContextSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the context subject: %v", err)
	}
	return []string{
		change,
		sid + "." + ctx + "." + change,
		string(kind) + "." + sid + "." + ctx + "." + change,
		sid + "." + ctx + "." + string(kind),
		subject + "." + string(kind),
		subject + "." + change,
	}
}

// Every record kind catch-up writes stores, and carries no Nats-Msg-Id, although a session has
// first stored a message in ENVOY_NOTIFICATIONS under each id a derived-id writer would give it
// (derivedIDs, derivedLetterIDs): the test writer stores those messages on the session's direct
// subject, which a session's send reaches, before each of catch-up's writes. The inventory walks
// the closed list of context record kinds and fails for a kind catch-up writes that has no row
// here; it walks only the context record kinds catch-up writes, so the owner's retirement, which
// fan-out writes and catch-up never does, has none. The dead-letter record, a record type of its
// own beside that list, is the inventory's last row.
func TestEveryCatchupRecordStoresWithNoMsgIdUnderATakenId(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	writes := map[listenerwire.CatchupContextRecordKind]func(change string) uint64{
		listenerwire.CatchupContextRegistration: func(change string) uint64 {
			request := c.registerRequest(alphaTopic)
			request = acknowledging(request, challenged(t, "the registration of a new context", c.registerWith(request)).Challenge)
			request.Change = change
			return admitted(t, "the registration", c.registerWith(request)).Commit.Seq
		},
		listenerwire.CatchupContextFollow: func(change string) uint64 {
			result, refusal := c.followAs(change, betaTopic)
			return stored(t, "the follow", result, refusal)
		},
		listenerwire.CatchupContextUnfollow: func(change string) uint64 {
			result, refusal := c.unfollowAs(change, alphaTopic)
			return stored(t, "the unfollow", result, refusal)
		},
		listenerwire.CatchupContextRetirement: func(change string) uint64 {
			result, refusal := c.retireAs(change)
			return stored(t, "the retirement", result, refusal)
		},
	}
	direct := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	subject := c.contextSubject()
	for _, kind := range listenerwire.AllCatchupContextRecordKinds {
		if kind == listenerwire.CatchupContextOwnerRetirement {
			continue
		}
		write, ok := writes[kind]
		if !ok {
			t.Errorf("catch-up writes the context record kind %s, which has no row here", kind)
			continue
		}
		change := newChangeID()
		for _, id := range derivedIDs(t, rigSession, c.ctx, kind, change) {
			c.sendUnderID(direct, id)
		}
		seq := write(change)
		msg, err := catchup.NextBySubject(testnats.Context(t), r.js, bus.Stream, subject, seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) || err == nil && msg.Sequence != seq {
			t.Errorf("the %s was answered with the sequence %d, which holds no record of %s: its record was lost", kind, seq, subject)
			continue
		}
		if err != nil {
			t.Fatalf("read the %s record at %d: %v", kind, seq, err)
		}
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
		if err != nil || string(record.Change.Kind) != string(kind) || record.Change.ID != change {
			t.Errorf("the sourced head at %d is %+v (%v), want the %s of change %s", seq, record, err, kind, change)
		}
		if ids := msg.Header.Values(jetstream.MsgIDHeader); len(ids) != 0 {
			t.Errorf("the %s record carries the Nats-Msg-Id %v, want none", kind, ids)
		}
	}
	for _, published := range slices.Concat(a.subjects(t), a.pinnedSubjects(t)) {
		if strings.HasPrefix(published, native.ContextPrefix) {
			t.Errorf("catch-up directly published a context record on %s", published)
		}
	}

	letters := r.contextOf(1, rigSession, 1)
	seq, digest := r.letterCopy(letters.ctx, "", "a refused message")
	request := refusal(seq)
	for _, taken := range derivedLetterIDs(t, letters, request, digest) {
		letters.sendUnderID(direct, taken)
	}
	letterSeq := letters.deadLettered(request)
	msg, err := catchup.NextBySubject(testnats.Context(t), r.js, bus.Stream, letters.deadLetterSubject(), letterSeq)
	if errors.Is(err, jetstream.ErrMsgNotFound) || err == nil && msg.Sequence != letterSeq {
		t.Fatalf("the dead letter was answered with the sequence %d, which holds no record of %s: its record was lost", letterSeq, letters.deadLetterSubject())
	}
	if err != nil {
		t.Fatalf("read the dead letter at %d: %v", letterSeq, err)
	}
	if record, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](msg.Data); err != nil || record.PublicationDigest != digest || record.MailboxSeq != seq {
		t.Errorf("the record at %d is %+v (%v), want the dead letter of the copy %s at %d", letterSeq, record, err, digest, seq)
	}
	if ids := msg.Header.Values(jetstream.MsgIDHeader); len(ids) != 0 {
		t.Errorf("the dead letter carries the Nats-Msg-Id %v, want none", ids)
	}
	t.Run("a witness record", witnessRecordStoresWithNoMsgId)
	t.Run("the generation key", generationKeyStoresWithNoMsgId)
	t.Run("the fallback sync", fallbackSyncStoresWithNoMsgId)
}

// witnessRecordStoresWithNoMsgId is item 41's witness row of
// TestEveryCatchupRecordStoresWithNoMsgIdUnderATakenId: on a context in the state of (24d) after its
// restore, with a message stored first under each id a derived-id writer would give the witness
// record, the registration's retry resolves new40 and writes the witness record by the bus's update
// on the head key's revision: it lands with no Nats-Msg-Id, and the same value sent with one is
// refused before publication.
func witnessRecordStoresWithNoMsgId(t *testing.T) {
	r := newRig(t, rigConfig{})
	state := testWrittenResolution(t, r, "24d")
	c := state.c
	registration := registrationOf(t, r, c)
	before := r.writer.Head(c.sid, c.ctx)
	direct := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	for _, id := range append(derivedIDs(t, rigSession, c.ctx, listenerwire.CatchupContextRegistration, registration.Change), c.contextSubject()+".witness") {
		c.sendUnderID(direct, id)
	}
	a := r.start("a", 0, replicaConfig{})
	answersPair(t, "the registration's retry", admitted(t, "the registration's retry", c.registerWith(registration)), registration.Change, listenerwire.CatchupHeadPair{Seq: 40, Stream: r.writer.RegistrationStream()})
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	stored, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, key)
	if err != nil {
		t.Fatal(err)
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](stored.Data)
	if err != nil || value.Registration.Witness == nil || value.Registration.Witness.Seq != 40 || value.Change.ID != before.Value.Change.ID {
		t.Fatalf("the head key holds %+v (%v), want the witness record of new40 over the head at %d", value, err, before.Revision)
	}
	if ids := stored.Header[jetstream.MsgIDHeader]; len(ids) != 0 {
		t.Errorf("the witness record carries the Nats-Msg-Id %v, want none", ids)
	}
	if conditions := stored.Header[jetstream.ExpectedLastSubjSeqHeader]; len(conditions) != 1 || conditions[0] != strconv.FormatUint(before.Revision, 10) {
		t.Errorf("the witness record was stored on the condition %v, want the head key's revision %d", conditions, before.Revision)
	}
	withID := bus.SubjectWrite{Subject: key, Header: map[string][]string{jetstream.MsgIDHeader: {registration.Change}}, Data: stored.Data}
	if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, withID, "", stored.Sequence); !errors.Is(err, bus.ErrPublishCarriesMsgID) {
		t.Errorf("the witness record sent with a Nats-Msg-Id was answered %v, want ErrPublishCarriesMsgID", err)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != stored.Sequence {
		t.Errorf("the witness record sent with a Nats-Msg-Id moved the head from %d to %d", stored.Sequence, h.Revision)
	}
	for _, published := range slices.Concat(a.subjects(t), a.pinnedSubjects(t)) {
		if strings.HasPrefix(published, native.ContextPrefix) {
			t.Errorf("catch-up directly published a context record on %s", published)
		}
	}
}

// storedWithNoMsgID fails t unless the bucket's message msg carries no Nats-Msg-Id and was stored on
// the condition that its key's last revision was revision, and unless the same value sent with a
// Nats-Msg-Id on that condition is refused before publication.
func storedWithNoMsgID(t *testing.T, r *rig, what string, msg bus.SubjectMessage, revision uint64) {
	t.Helper()
	if ids := msg.Header[jetstream.MsgIDHeader]; len(ids) != 0 {
		t.Errorf("%s carries the Nats-Msg-Id %v, want none", what, ids)
	}
	if conditions := msg.Header[jetstream.ExpectedLastSubjSeqHeader]; len(conditions) != 1 || conditions[0] != strconv.FormatUint(revision, 10) {
		t.Errorf("%s was stored on the condition %v, want its key's revision %d", what, conditions, revision)
	}
	withID := bus.SubjectWrite{Subject: msg.Subject, Header: map[string][]string{jetstream.MsgIDHeader: {newChangeID()}}, Data: msg.Data}
	if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, withID, "", msg.Sequence); !errors.Is(err, bus.ErrPublishCarriesMsgID) {
		t.Errorf("%s sent with a Nats-Msg-Id was answered %v, want ErrPublishCarriesMsgID", what, err)
	}
	if after := collectionPresent(t, r, strings.TrimPrefix(msg.Subject, "$KV."+native.ContextRecordsBucket+".")); after.Sequence != msg.Sequence {
		t.Errorf("%s sent with a Nats-Msg-Id moved its key from %d to %d", what, msg.Sequence, after.Sequence)
	}
}

// generationKeyStoresWithNoMsgId is item 41's generation-key row of
// TestEveryCatchupRecordStoresWithNoMsgIdUnderATakenId: with a message stored first under each id a
// derived-id writer would give the key, a collection pass creates g.<generation> with an empty body
// by a create at revision 0, with no Nats-Msg-Id, and the same create sent with one is refused before
// publication.
func generationKeyStoresWithNoMsgId(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	generation := r.writer.ContextRecordsIdentity()
	key, err := listenerwire.CatchupGenerationKey(generation)
	if err != nil {
		t.Fatal(err)
	}
	direct := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	for _, id := range []string{generation, key, "$KV." + native.ContextRecordsBucket + "." + key} {
		c.sendUnderID(direct, id)
	}
	collectionPass(t, passCollector(a))
	created := collectionPresent(t, r, key)
	if len(created.Data) != 0 {
		t.Errorf("the generation key holds %q, want an empty body", created.Data)
	}
	storedWithNoMsgID(t, r, "the generation key", created, 0)
}

// fallbackSyncStoresWithNoMsgId is item 41's fallback-sync row of
// TestEveryCatchupRecordStoresWithNoMsgIdUnderATakenId: with a message stored first under each id a
// derived-id writer would give h.sync, a pass whose due context no read proves puts its fallback sync
// as an update conditional on the h.sync revision it read, with no Nats-Msg-Id, and the same update
// sent with one is refused before publication.
func fallbackSyncStoresWithNoMsgId(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	landedHead(t, r, c)
	direct := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	for _, id := range []string{native.ContextSyncKey, native.ContextSyncKeySubject, native.ContextSyncSubject} {
		c.sendUnderID(direct, id)
	}
	before, _ := collectionKey(t, r, native.ContextSyncKey)
	dropContextRecords(t, r)
	clock.advance(73 * time.Hour)
	collectionPass(t, passCollector(a))
	synced := collectionPresent(t, r, native.ContextSyncKey)
	if synced.Sequence <= before.Sequence {
		t.Fatalf("the pass stored no fallback sync: h.sync is at %d, as before it", synced.Sequence)
	}
	storedWithNoMsgID(t, r, "the fallback sync", synced, before.Sequence)
}

// derivedLetterIDs are the Nats-Msg-Id values a writer that derives a dead letter's id from what
// it names would set for the dead letter request asks of context c, of the copy whose publication
// digest is digest: the request's id, the copy's mailbox sequence and digest, and the notice's
// dedupe key, each of which the session that sends the request knows.
func derivedLetterIDs(t *testing.T, c *contextClient, request listenerwire.CatchupDeadLetterRequest, digest string) []string {
	t.Helper()
	subject := c.deadLetterSubject()
	seq := native.FormatSequence(request.MailboxSeq)
	return []string{
		request.RequestID,
		c.sid + "." + c.ctx + "." + request.RequestID,
		string(listenerwire.CatchupVerbDeadLetter) + "." + c.sid + "." + c.ctx + "." + request.RequestID,
		subject + "." + request.RequestID,
		digest,
		c.sid + "." + c.ctx + "." + digest,
		subject + "." + digest,
		c.sid + "." + c.ctx + "." + seq,
		subject + "." + seq,
		c.letterKey(digest),
	}
}

// A dead letter whose store acknowledgement is dropped is resolved by reading the subject: the
// replica's proxy holds back the acknowledgement of the dead letter's publish, so the service
// reads the dead-letter subject, finds its record by the copy's publication digest, and answers
// it; the subject holds that one record, the replica published one record on it, and the sender
// holds one notice.
func TestADroppedDeadLetterAcknowledgementIsResolvedByReadingTheSubject(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	next := r.streamInfo(bus.Stream).State.LastSeq + 1
	dropped := a.proxy.WithholdPublishAck(bus.Stream, next)
	t.Cleanup(dropped.Release)
	recordSeq := c.deadLettered(refusal(seq))
	select {
	case <-dropped.Held():
	default:
		t.Fatalf("the dead letter's acknowledgement at %d was not held back, so nothing was dropped", next)
	}
	if recordSeq != next {
		t.Errorf("the dead letter was answered with the sequence %d, want its record's %d", recordSeq, next)
	}
	letters := c.deadLetters()
	if len(letters) != 1 || letters[0].seq != next || letters[0].record.PublicationDigest != digest {
		t.Errorf("the dead-letter subject holds %+v, want one record of %s at %d", letters, digest, next)
	}
	if n := a.count(t, c.deadLetterSubject()); n != 1 {
		t.Errorf("the replica published %d times on %s during the dead letter, want one record", n, c.deadLetterSubject())
	}
	if len(letters) == 1 {
		c.oneNotice("the notice of the dead letter whose acknowledgement was dropped", letterNotice, letters[0])
	}
}

// A retirement whose store acknowledgement is dropped is resolved by reading the subject: the
// replica's pinned proxy holds back the acknowledgement of the retirement's publish, so the service
// reads the context subject, finds its retirement there, and answers it; the subject holds that one
// retirement after the registration, and the replica published one record on it, on its pinned
// connection.
func TestARetirementWhoseAcknowledgementIsDroppedIsReadBack(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	registration := c.registered(alphaTopic)
	next := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq + 1
	dropped := a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, next)
	t.Cleanup(dropped.Release)
	change := newChangeID()
	before, pinnedBefore := len(a.subjects(t)), len(a.pinnedSubjects(t))
	result, refusal := c.retireAs(change)
	seq := stored(t, "the retirement whose acknowledgement was dropped", result, refusal)
	select {
	case <-dropped.Held():
	default:
		t.Fatalf("the retirement's acknowledgement at %d was not held back, so nothing was dropped", next)
	}
	head := r.writer.Head(c.sid, c.ctx)
	landed := r.writer.Landed(c.sid, c.ctx, head.Revision)
	if head.Revision != next || seq != landed {
		t.Errorf("the retirement answered %d, head revision %d; want sourced position %d of revision %d", seq, head.Revision, landed, next)
	}
	records := c.records()
	if len(records) != 2 || records[0].seq != registration.Commit.Seq || records[1].seq != landed ||
		records[1].record.Change.Kind != listenerwire.CatchupChangeRetirement || records[1].record.Change.ID != change {
		t.Errorf("the head subject holds %+v, want one retirement of change %s at %d", records, change, landed)
	}
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	pinned, reconnecting := a.pinnedSubjects(t)[pinnedBefore:], a.subjects(t)[before:]
	if n := slices.Index(pinned, key); n < 0 || slices.Contains(pinned[n+1:], key) || slices.Contains(reconnecting, key) ||
		slices.Contains(slices.Concat(pinned, reconnecting), c.contextSubject()) {
		t.Errorf("the replica published %v on its pinned connection and %v on its other connections during retirement, want one head-key write to %s on the pinned one and no direct context publish", pinned, reconnecting, key)
	}
}

// sendUnderID is a low-privilege session taking id first on its own direct subject.
func (c *contextClient) sendUnderID(subject, id string) {
	c.t.Helper()
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(jetstream.MsgIDHeader, id)
	msg.Data = []byte(`{"taken":"` + id + `"}`)
	reply, err := c.conn.RequestMsgWithContext(testnats.Context(c.t), msg)
	if err != nil {
		c.t.Fatalf("the session's send under %s: %v", id, err)
	}
	var ack struct {
		Stream    string `json:"stream"`
		Seq       uint64 `json:"seq"`
		Duplicate bool   `json:"duplicate"`
		Error     any    `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &ack); err != nil || ack.Stream != bus.Stream || ack.Seq == 0 || ack.Duplicate || ack.Error != nil {
		c.t.Fatalf("the session's send under %s was answered %q (%v), want a fresh %s store", id, reply.Data, err, bus.Stream)
	}
}
