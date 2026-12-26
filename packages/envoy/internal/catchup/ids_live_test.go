//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/contextstate"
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
// fan-out writes and catch-up never does, has none. After each write, before its answer is
// checked, catch-up has published no context record directly. The dead-letter record, a record
// type of its own beside that list, is the inventory's next row, and its notice lands under
// catch-up's notice id of the record's nonce although the session first took the notice id built
// from the copy's publication digest. Each of catch-up's writes of the context's head key, the
// creation record, the commits, the registration's confirmation and the collection record among
// them, is an update on the key's revision with no Nats-Msg-Id, and so is each write of a
// predecessor-progress key: the inherited read's create and the progress report's update. Each
// index key a follow stores, with a message stored first under each id a derived-id writer would
// give it, carries no Nats-Msg-Id and is published once, on the replica's pinned connection.
func TestEveryCatchupRecordStoresWithNoMsgIdUnderATakenId(t *testing.T) {
	const successor, predecessor = "ses_ids_successor", "ses_ids_predecessor"
	r := newRig(t, rigConfig{sessions: []string{successor}})
	chains := catchuptest.NewChains()
	chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
	clock := &collectionClock{}
	headKey := catchuptest.HeadKey(t, rigSession, contextIDOf(t, rigSession, 0))
	replaced := &recorder[bus.SubjectMessage]{}
	// The bucket keeps one message of each key, so each message of the head key is read just
	// before the write that replaces it.
	beforeHeadWrite := func(ctx context.Context, subject string) {
		if subject != headKey {
			return
		}
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
		switch {
		case err == nil:
			replaced.add(msg)
		case !errors.Is(err, bus.ErrNoMessage):
			t.Errorf("read the head key before a write of it: %v", err)
		}
	}
	a := r.start("a", 0, replicaConfig{now: clock.now, chain: chains, hooks: catchup.Hooks{BucketWriting: beforeHeadWrite}})
	c := r.contextOf(1, rigSession, 0)
	direct := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	writes := map[listenerwire.CatchupContextRecordKind]func(change string) func() uint64{
		listenerwire.CatchupContextRegistration: func(change string) func() uint64 {
			request := c.registerRequest(alphaTopic)
			request = acknowledging(request, challenged(t, "the registration of a new context", c.registerWith(request)).Challenge)
			request.Change = change
			answer := c.registerWith(request)
			return func() uint64 { return admitted(t, "the registration", answer).Commit.Seq }
		},
		listenerwire.CatchupContextFollow: func(change string) func() uint64 {
			follower, _ := indexKeysOf(t, c, betaTopic, false)
			patternFollower, pattern := indexKeysOf(t, c, patternTopic, true)
			keys := []string{follower, patternFollower, pattern}
			for _, key := range keys {
				for _, id := range []string{key, "$KV." + native.ContextRecordsBucket + "." + key, change + "." + key} {
					c.sendUnderID(direct, id)
				}
			}
			pinnedFrom, otherFrom := len(a.pinnedSubjects(t)), len(a.subjects(t))
			result, refusal := c.followAs(change, betaTopic, patternTopic)
			return func() uint64 {
				seq := stored(t, "the follow", result, refusal)
				indexKeysStoredOnceWithNoMsgID(t, r, a, c, keys, pinnedFrom, otherFrom)
				return seq
			}
		},
		listenerwire.CatchupContextUnfollow: func(change string) func() uint64 {
			result, refusal := c.unfollowAs(change, alphaTopic)
			return func() uint64 { return stored(t, "the unfollow", result, refusal) }
		},
		listenerwire.CatchupContextRetirement: func(change string) func() uint64 {
			result, refusal := c.retireAs(change)
			return func() uint64 { return stored(t, "the retirement", result, refusal) }
		},
	}
	subject := c.contextSubject()
	var published, pinned int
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
		answered := write(change)
		// A commit published in place of its head-key write leaves no head to answer from, so the
		// replica's publishes are read before the answer's check can stop the test.
		subjects, pinnedSubjects := a.subjects(t), a.pinnedSubjects(t)
		for _, out := range slices.Concat(subjects[published:], pinnedSubjects[pinned:]) {
			if strings.HasPrefix(out, native.ContextPrefix) {
				t.Errorf("catch-up directly published a context record on %s", out)
			}
		}
		published, pinned = len(subjects), len(pinnedSubjects)
		seq := answered()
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

	letters := r.contextOf(1, rigSession, 1)
	seq, digest := r.letterCopy(letters.ctx, "", "a refused message")
	request := c.refusal(seq)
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
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](msg.Data)
	if err != nil || record.PublicationDigest != digest || record.MailboxSeq != seq {
		t.Fatalf("the record at %d is %+v (%v), want the dead letter of the copy %s at %d", letterSeq, record, err, digest, seq)
	}
	letters.oneNotice("the notice of the dead letter whose derived ids the session took first", letterNotice, storedLetter{seq: letterSeq, record: record})
	if ids := msg.Header.Values(jetstream.MsgIDHeader); len(ids) != 0 {
		t.Errorf("the dead letter carries the Nats-Msg-Id %v, want none", ids)
	}

	cid, _ := r.registerContext(successor)
	s := r.clientOf(1, successor, cid)
	inherited := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: newContext()})
	answer, frames := s.inherit("", nil)
	requireInherited(t, answer, frames, inherited)
	r.idleOf(successor, cid)
	created := progressKey(t, r, successor, cid, predecessor)
	writtenOn(t, "the inherited read's predecessor progress", created, 0)
	requirePredecessorMail(t, s.tailProgress(native.ProgressReport{{Session: predecessor, LastSeq: inherited}}), false)
	if reported := progressKey(t, r, successor, cid, predecessor); reported.Sequence <= created.Sequence {
		t.Errorf("the progress report stored no predecessor progress: its key is at %d, as the inherited read left it", reported.Sequence)
	} else {
		writtenOn(t, "the progress report's predecessor progress", reported, created.Sequence)
	}

	clock.advance(73 * time.Hour)
	attempt := collectionAttempt(t, passCollector(a), c.ctx)
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatalf("collect the retired context: %v", err)
	}
	collected, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, headKey)
	if err != nil {
		t.Fatalf("read the head key after its collection record: %v", err)
	}
	headWritesAreUpdates(t, append(replaced.all(), collected))

	t.Run("a witness record", witnessRecordStoresWithNoMsgId)
	t.Run("the generation key", generationKeyStoresWithNoMsgId)
	t.Run("the sync record and the fallback sync", fallbackSyncStoresWithNoMsgId)
	t.Run("the read fence", readFenceStoresWithNoMsgId)
}

// headWritesAreUpdates fails t unless each of writes, the messages of one head key in the order the
// bucket stored them, carries no Nats-Msg-Id and was stored on the condition that the key's last
// revision was the one of the message before it, 0 for the first, and unless they hold a creation
// record, a registration's confirmation and a collection record. A message read twice, before two
// attempts at one write, counts once.
func headWritesAreUpdates(t *testing.T, writes []bus.SubjectMessage) {
	t.Helper()
	var creation, confirmation, collection bool
	last := uint64(0)
	for _, msg := range writes {
		if msg.Sequence == last {
			continue
		}
		what := fmt.Sprintf("the head key's write at %d", msg.Sequence)
		if value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data); err == nil {
			switch {
			case value.Collect != nil:
				what, collection = fmt.Sprintf("the collection record at %d", msg.Sequence), true
			case value.Change.Kind == listenerwire.CatchupChangeRegistration && value.Registration.ContextRetirementPair != nil:
				what, confirmation = fmt.Sprintf("the registration's confirmation at %d", msg.Sequence), true
			}
		} else if created, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](msg.Data); err == nil && created.Create {
			what, creation = fmt.Sprintf("the creation record at %d", msg.Sequence), true
		}
		writtenOn(t, what, msg, last)
		last = msg.Sequence
	}
	if !creation || !confirmation || !collection {
		t.Errorf("the head key's writes held a creation record %t, a registration's confirmation %t and a collection record %t, want each", creation, confirmation, collection)
	}
}

// writtenOn fails t unless msg, a key's message in its bucket's stream, carries no Nats-Msg-Id and
// was stored on the condition that the key's last revision was revision: an update on the key's
// revision, or a create where revision is 0.
func writtenOn(t *testing.T, what string, msg bus.SubjectMessage, revision uint64) {
	t.Helper()
	if ids := msg.Header[jetstream.MsgIDHeader]; len(ids) != 0 {
		t.Errorf("%s carries the Nats-Msg-Id %v, want none", what, ids)
	}
	if conditions := msg.Header[jetstream.ExpectedLastSubjSeqHeader]; len(conditions) != 1 || conditions[0] != strconv.FormatUint(revision, 10) {
		t.Errorf("%s was stored on the condition %v, want its key's revision %d", what, conditions, revision)
	}
}

// indexKeysStoredOnceWithNoMsgID fails t unless each of keys, an index key of c's context that a
// follow stored, carries no Nats-Msg-Id, expects c's head key subject, and was published once on
// replica a's pinned connection since pinnedFrom of its publishes there and never on its other
// connections since otherFrom: one send with no retry, through no KeyValue handle.
func indexKeysStoredOnceWithNoMsgID(t *testing.T, r *rig, a *replica, c *contextClient, keys []string, pinnedFrom, otherFrom int) {
	t.Helper()
	head, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	pinnedSent, otherSent := a.pinnedSubjects(t)[pinnedFrom:], a.subjects(t)[otherFrom:]
	for _, key := range keys {
		msg := collectionPresent(t, r, key)
		if ids := msg.Header[jetstream.MsgIDHeader]; len(ids) != 0 {
			t.Errorf("the index key %s carries the Nats-Msg-Id %v, want none", key, ids)
		}
		requireFencedOn(t, "the index key "+key, msg, head, 1)
		pinnedSends, otherSends := 0, 0
		for _, sent := range pinnedSent {
			if sent == msg.Subject {
				pinnedSends++
			}
		}
		for _, sent := range otherSent {
			if sent == msg.Subject {
				otherSends++
			}
		}
		if pinnedSends != 1 || otherSends != 0 {
			t.Errorf("the follow published the index key %s %d times on its pinned connection and %d on its other connections, want once on the pinned one", key, pinnedSends, otherSends)
		}
	}
}

// progressKey is the predecessor-progress key of session sid's context cid for pred as the
// positions bucket's stream holds it.
func progressKey(t *testing.T, r *rig, sid, cid, pred string) bus.SubjectMessage {
	t.Helper()
	subject, err := native.PredecessorProgressKeySubject(sid, cid, pred)
	if err != nil {
		t.Fatalf("the predecessor-progress key: %v", err)
	}
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), "KV_"+native.PositionsBucket, subject)
	if err != nil {
		t.Fatalf("read the predecessor-progress key %s: %v", subject, err)
	}
	return msg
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
	answersPair(t, "the registration's retry", admitted(t, "the registration's retry", c.registerWith(registration)), registration.Change, native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()})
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
	writtenOn(t, what, msg, revision)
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
// publication. ENVOY_NOTIFICATIONS holds no copy of the key once a head written after it has landed
// there: the bucket's one source delivers in the order the bucket stored, so a copy of the key would
// have landed first.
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
	fence := newContext()
	r.writer.Landed(rigSession, fence, r.writer.WriteHead(rigSession, fence, listenerwire.CatchupContextCreation{Create: true}, 0))
	client := &bus.Client{Conn: r.operator}
	for from := uint64(1); ; {
		msg, err := client.NextBySubject(testnats.Context(t), bus.Stream, ">", from)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("read %s from %d: %v", bus.Stream, from, err)
		}
		from = msg.Sequence + 1
		for _, source := range msg.Header["Nats-Stream-Source"] {
			if origin, ok := contextstate.ReadSourceOrigin(source, catchuptest.ContextRecordsStream, ""); ok && origin.Revision == created.Sequence {
				t.Errorf("%s holds a copy of the generation key at %d on %s (Nats-Stream-Source %q)", bus.Stream, msg.Sequence, msg.Subject, source)
			}
		}
	}
}

// fallbackSyncStoresWithNoMsgId is item 41's sync rows of
// TestEveryCatchupRecordStoresWithNoMsgIdUnderATakenId, with a message stored first under each id a
// derived-id writer would give h.sync. A landing wait whose head's record has left
// ENVOY_NOTIFICATIONS proves the head by a sync record, a put with no condition and no Nats-Msg-Id.
// A pass whose due context no read proves puts its fallback sync as an update conditional on the
// h.sync revision it read, with no Nats-Msg-Id, and the same update sent with one is refused before
// publication.
func fallbackSyncStoresWithNoMsgId(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	h := landedHead(t, r, c)
	direct := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	for _, id := range []string{native.ContextSyncKey, native.ContextSyncKeySubject, native.ContextSyncSubject} {
		c.sendUnderID(direct, id)
	}
	earlier, _ := collectionKey(t, r, native.ContextSyncKey)
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(testnats.Context(t), r.writer.Landed(c.sid, c.ctx, h.Revision)); err != nil {
		t.Fatal(err)
	}
	if landed, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err != nil || stale || landed != 0 {
		t.Fatalf("the landing wait of a head whose record left the stream answered %d, stale %v, %v; want it proved by a sync record", landed, stale, err)
	}
	before := collectionPresent(t, r, native.ContextSyncKey)
	if before.Sequence <= earlier.Sequence {
		t.Fatalf("the landing wait stored no sync record: h.sync is at %d, as before it", before.Sequence)
	}
	if ids := before.Header[jetstream.MsgIDHeader]; len(ids) != 0 {
		t.Errorf("the sync record carries the Nats-Msg-Id %v, want none", ids)
	}
	if conditions := before.Header[jetstream.ExpectedLastSubjSeqHeader]; len(conditions) != 0 {
		t.Errorf("the sync record was stored on the condition %v, want a put on none", conditions)
	}
	dropContextRecords(t, r)
	clock.advance(73 * time.Hour)
	collectionPass(t, passCollector(a))
	synced := collectionPresent(t, r, native.ContextSyncKey)
	if synced.Sequence <= before.Sequence {
		t.Fatalf("the pass stored no fallback sync: h.sync is at %d, as before it", synced.Sequence)
	}
	storedWithNoMsgID(t, r, "the fallback sync", synced, before.Sequence)
}

// readFenceStoresWithNoMsgId is the read fence's row of
// TestEveryCatchupRecordStoresWithNoMsgIdUnderATakenId: with a message stored first under each id a
// derived-id writer would give the fence, its key, its key's subject and its head key's subject, a
// read fence stores with no Nats-Msg-Id, on the condition that the head key's subject is at the
// revision it read, and the same value sent with one is refused before publication.
func readFenceStoresWithNoMsgId(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	key := fenceKeyOf(t, c.sid)
	direct := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	for _, id := range []string{key, "$KV." + native.ContextRecordsBucket + "." + key, catchuptest.HeadKey(t, c.sid, c.ctx)} {
		c.sendUnderID(direct, id)
	}
	current := r.writer.Head(c.sid, c.ctx).Revision
	if _, err := catchup.ReadFenceForTest(testnats.Context(t), a.service, c.sid, c.ctx, "unknown"); err != nil {
		t.Fatalf("the read fence: %v", err)
	}
	fence := requireFenceOver(t, r, c, current)
	withID := bus.SubjectWrite{Subject: fence.Subject, Header: map[string][]string{jetstream.MsgIDHeader: {newChangeID()}}, Data: fence.Data}
	if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, withID, "", fence.Sequence); !errors.Is(err, bus.ErrPublishCarriesMsgID) {
		t.Errorf("the read fence sent with a Nats-Msg-Id was answered %v, want ErrPublishCarriesMsgID", err)
	}
	if after := collectionPresent(t, r, key); after.Sequence != fence.Sequence {
		t.Errorf("the read fence sent with a Nats-Msg-Id moved its key from %d to %d", fence.Sequence, after.Sequence)
	}
}

// derivedLetterIDs are the Nats-Msg-Id values a writer that derives a dead letter's id from what
// it names would set for the dead letter request asks of context c, of the copy whose publication
// digest is digest: the request's id, the copy's mailbox sequence and digest, the notice's dedupe
// key, and catch-up's notice id built from the digest in place of the record's nonce, each of
// which the session that sends the request knows.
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
		"notice.catchup." + digest,
	}
}

// A dead letter whose store acknowledgement is dropped is resolved by reading the subject: the
// replica's pinned proxy holds back the acknowledgement of the dead letter's publish, so the service
// reads the dead-letter subject, finds its record by the copy's publication digest, and answers
// it; the subject holds that one record, the replica published one record on it, and the sender
// holds one notice.
func TestADroppedDeadLetterAcknowledgementIsResolvedByReadingTheSubject(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	next := r.streamInfo(bus.Stream).State.LastSeq + 1
	dropped := a.pinned.WithholdPublishAck(bus.Stream, next)
	t.Cleanup(dropped.Release)
	recordSeq := c.deadLettered(c.refusal(seq))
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
