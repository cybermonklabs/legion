//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// bucketEvent is one append a replica was about to make, or one read of a head subject's newest
// record by a landing wait, in the order the replica's hooks saw them.
type bucketEvent struct {
	subject  string
	landing  bool
	revision uint64
}

// Step 1 stores only a key that holds no value: a follow of a topic whose text is 25 hours old and
// of one whose text is missing stores the missing text, with its follower index key, before its
// step 2 reads the head, and leaves the old text, which step 2 stores again once, after its read of
// the head, with the bytes it read and fenced on the head it read. The replica's clock runs 25
// hours ahead of the servers', which stamp each stored time, so step 2 finds the text step 1 stored
// 25 hours old too and may store it again.
func TestStep1StoresOnlyAKeyThatHoldsNoValue(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	c := r.contextOf(1, rigSession, 0)
	recordsSubject, err := native.ContextSubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	headSubject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu     sync.Mutex
		events []bucketEvent
		armed  atomic.Bool
	)
	r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
		BucketWriting: func(_ context.Context, subject string) {
			if armed.Load() {
				mu.Lock()
				events = append(events, bucketEvent{subject: subject})
				mu.Unlock()
			}
		},
		LandingReading: func(_ context.Context, subject string, revision uint64) {
			if armed.Load() && subject == recordsSubject {
				mu.Lock()
				events = append(events, bucketEvent{landing: true, revision: revision})
				mu.Unlock()
			}
		},
	}})
	c.registered()
	const old, missing = "notifications.test.step1.old", "notifications.test.step1.missing"
	oldKey, missingKey := collectionTopic(t, c.ctx, old), collectionTopic(t, c.ctx, missing)
	oldSubject, missingSubject := "$KV."+native.ContextRecordsBucket+"."+oldKey, "$KV."+native.ContextRecordsBucket+"."+missingKey
	r.writer.WriteKey(oldKey, []byte(old), 0)
	before := collectionPresent(t, r, oldKey)
	clock.advance(25 * time.Hour)

	armed.Store(true)
	c.followed(old, missing)
	armed.Store(false)
	mu.Lock()
	seen := slices.Clone(events)
	mu.Unlock()
	read := slices.IndexFunc(seen, func(e bucketEvent) bool { return e.landing })
	if read < 0 {
		t.Fatalf("the follow's step 2 read no head subject: %+v", seen)
	}
	var missingAt, oldAt []int
	for n, e := range seen {
		switch e.subject {
		case missingSubject:
			missingAt = append(missingAt, n)
		case oldSubject:
			oldAt = append(oldAt, n)
		}
	}
	if len(missingAt) == 0 || missingAt[0] > read {
		t.Errorf("the missing text was stored at events %v, step 2's first read of the head at %d; want it stored by step 1 before that read: %+v", missingAt, read, seen)
	}
	if len(oldAt) != 1 || oldAt[0] < read {
		t.Errorf("the 25-hour-old text was stored at events %v, step 2's first read of the head at %d; want it stored once, by step 2 after that read: %+v", oldAt, read, seen)
	}
	revision := seen[read].revision
	text := collectionPresent(t, r, oldKey)
	if text.Sequence == before.Sequence || !bytes.Equal(text.Data, before.Data) {
		t.Errorf("the 25-hour-old text holds %q at %d, want the %q it held at %d stored again", text.Data, text.Sequence, before.Data, before.Sequence)
	}
	requireFencedAt(t, "step 2's store again of the 25-hour-old text", headSubject, revision, text)
	collectionPresent(t, r, missingKey)
}

// Step 2 stores an index key of a stored text that is missing, or whose value names another
// session, built from the change's sid and ctx and, for a pattern index key, the topic: once a
// follow's step 1 has run, a delete of the topic's follower index key and a write of another
// session's value to its pattern index key leave both for step 2, which stores both again in one
// batch fenced on the head it read, and the follow commits.
func TestStep2StoresAMissingOrWrongIndexKeyFromTheChangesSidAndCtx(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	recordsSubject, err := native.ContextSubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	headSubject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	landing := newStepHold(recordsSubject)
	var revision atomic.Uint64
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{LandingReading: func(ctx context.Context, subject string, at uint64) {
		if subject == recordsSubject && landing.armed.Load() {
			revision.Store(at)
		}
		landing.at(ctx, subject)
	}}})
	c.registered()
	c.followed(patternTopic)
	follower, pattern := indexKeysOf(t, c, patternTopic, true)
	f, w := collectionPresent(t, r, follower), collectionPresent(t, r, pattern)

	landing.arm()
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{patternTopic}}
	done := collectionAsync(c, listenerwire.CatchupVerbFollow, encode(t, request))
	testwait.Receive(t, "the follow's step 2 at its landing wait", landing.reached)
	client := &bus.Client{Conn: r.operator}
	marker := bus.SubjectWrite{Subject: f.Subject, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
	if _, err := client.PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, marker, "", f.Sequence); err != nil {
		t.Fatalf("delete the follower index key %s at %d: %v", follower, f.Sequence, err)
	}
	wrong, err := listenerwire.EncodeCatchupPatternIndex("ses_index_other", c.ctx, patternTopic)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.WriteKey(pattern, wrong, w.Sequence)
	landing.let()
	raw := collectionReply(t, done)
	if answer, err := native.DecodeContextCommitAnswer(raw); err != nil || answer.Change != request.Change {
		t.Fatalf("the follow whose index keys went after its step 1 = %q, %v; want its commit", raw, err)
	}
	storedF, storedW := collectionPresent(t, r, follower), collectionPresent(t, r, pattern)
	requireIndexValues(t, c, patternTopic, storedF, storedW)
	requireOneBatch(t, "step 2's index keys", storedF, storedW)
	requireFencedAt(t, "step 2's index keys", headSubject, revision.Load(), storedF, storedW)
}

// Step 2 charges the index keys that went since step 1 in one write of the budget record, whatever
// their number (R7: "in one write of the budget record"): once a follow of two stored topics has run
// its step 1, which stores nothing, a delete of each topic's follower index key leaves both for step
// 2, and the follow commits with both stored after one write of the budget, which falls by their
// charge.
func TestStep2ChargesTheIndexKeysItFindsMissingInOneWrite(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	recordsSubject, err := native.ContextSubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	landing := newStepHold(recordsSubject)
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now, LandingReading: func(ctx context.Context, subject string, _ uint64) {
		landing.at(ctx, subject)
	}}})
	c.registered()
	topics := []string{alphaTopic, betaTopic}
	c.followed(topics...)
	budget := "$KV." + native.ContextRecordsBucket + "." + budgetKey(t, c)
	before, written := budgetValue(t, r, c).Balance, a.count(t, budget)

	landing.arm()
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: topics}
	done := collectionAsync(c, listenerwire.CatchupVerbFollow, encode(t, request))
	testwait.Receive(t, "the follow's step 2 at its landing wait", landing.reached)
	want := before
	for _, topic := range topics {
		follower, _ := indexKeysOf(t, c, topic, false)
		held := collectionPresent(t, r, follower)
		marker := bus.SubjectWrite{Subject: held.Subject, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
		if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, marker, "", held.Sequence); err != nil {
			t.Fatalf("delete the follower index key %s at %d: %v", follower, held.Sequence, err)
		}
		want -= expectedIndexCost(t, c, topic)
	}
	landing.let()
	raw := collectionReply(t, done)
	if answer, err := native.DecodeContextCommitAnswer(raw); err != nil || answer.Change != request.Change {
		t.Fatalf("the follow whose index keys went after its step 1 = %q, %v; want its commit", raw, err)
	}
	for _, topic := range topics {
		follower, _ := indexKeysOf(t, c, topic, false)
		collectionPresent(t, r, follower)
	}
	if n := a.count(t, budget) - written; n != 1 {
		t.Errorf("the follow wrote the budget %d times for two index keys, want once", n)
	}
	if got := budgetValue(t, r, c).Balance; got != want {
		t.Errorf("the follow left a balance of %d, want %d", got, want)
	}
}

// A pass stores again a needed text more than 48 hours old with the bytes its fourth step reads,
// conditional on the key's own revision, naming the head key's subject in Envoy-Context-Head and
// expecting nothing of the head. A write of the key between that read and the store refuses the
// store again, and the pass leaves the context with no collection record.
func TestTheCollectorsStoreAgainNamesTheHeadInEnvoyContextHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var interfere atomic.Pointer[string]
	written := make(chan error, 1)
	var writtenAt atomic.Uint64
	writing := func(ctx context.Context, subject string) {
		if on := interfere.Load(); on == nil || *on != subject || !interfere.CompareAndSwap(on, nil) {
			return
		}
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
		if err == nil {
			var at uint64
			at, err = writeKeyOn(r, subject, msg.Data, msg.Sequence)
			writtenAt.Store(at)
		}
		written <- err
	}
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketWriting: writing}})
	c := r.contextOf(1, rigSession, 0)
	const topic = "notifications.test.collect.again.named"
	c.registered(topic)
	key := collectionTopic(t, c.ctx, topic)
	before := collectionPresent(t, r, key)
	headSubject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(49 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
	again := collectionPresent(t, r, key)
	if again.Sequence <= before.Sequence || !bytes.Equal(again.Data, before.Data) {
		t.Errorf("the needed text holds %q at %d after the pass, want its %q stored again after %d", again.Data, again.Sequence, before.Data, before.Sequence)
	}
	if named := headerValueOf(again.Header, contextHeadHeader); named != headSubject {
		t.Errorf("the collector's store again of the text carries %v, want %s naming %s", again.Header, contextHeadHeader, headSubject)
	}
	if headerValueOf(again.Header, jetstream.ExpectedLastSubjSeqSubjHeader) != "" || headerValueOf(again.Header, jetstream.ExpectedLastSubjSeqHeader) != strconv.FormatUint(before.Sequence, 10) {
		t.Errorf("the collector's store again of the text carries %v, want its own key's revision %d as its expectation and no expectation of the head", again.Header, before.Sequence)
	}

	d := r.contextOf(1, rigSession, 1)
	d.registered(topic)
	dKey := collectionTopic(t, d.ctx, topic)
	dSubject := "$KV." + native.ContextRecordsBucket + "." + dKey
	interfere.Store(&dSubject)
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), d.ctx)
	collected := attempt.Collect(testnats.Context(t))
	if err := testwait.Receive(t, "the write of the text between the pass's read and its store again", written); err != nil {
		t.Fatalf("write the text %s: %v", dKey, err)
	}
	if collected == nil {
		t.Errorf("the pass whose store again a write of the key refused went on with the context")
	}
	if held := collectionPresent(t, r, dKey); held.Sequence != writtenAt.Load() {
		t.Errorf("the text %s is at %d, want the write at %d that refused the pass's store again", dKey, held.Sequence, writtenAt.Load())
	}
	if h := r.writer.Head(d.sid, d.ctx); h.Value == nil || h.Value.Collect != nil {
		t.Errorf("the head of the context the pass left is %+v, want its registration with no collection record", h)
	}
}

// Each write of envoy_context_records whose header block, the bus's expectation headers counted,
// is above its declared bound is refused before it is sent. With each bound held one byte below the
// block a write of its kind just stored, the next write of that kind answers the refusal, the bus's
// recorder of conditional writes sees no send of it, and its key holds nothing new: a witness record
// on the head, within 256 bytes; an authority part fenced on the head, and a staged part that names
// the head in Envoy-Context-Head, within 2,048 bytes more; a topic text with its index keys in one
// batch fenced on the head, within 256 bytes more again; and a registration's slot record and head
// in one batch, within 256 + 256 bytes.
func TestABucketWriteWithAHeaderBlockAboveItsBoundIsNotSent(t *testing.T) {
	const base, line, batch = 256, 2048, 256
	r := newRig(t, rigConfig{})
	var (
		mu    sync.Mutex
		sends []bus.ConditionalSend
	)
	record := func(send bus.ConditionalSend) {
		mu.Lock()
		defer mu.Unlock()
		sends = append(sends, send)
	}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClientDialed: func(client *bus.Client) { client.RecordConditionalSendsForTest(record) }}})
	s, ctx := a.service, testwait.Context(t)
	sentOn := func(subjects ...string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, send := range sends {
			if slices.Contains(subjects, send.Subject) {
				n++
			}
		}
		return n
	}
	refused := func(what string, write func() error, subjects ...string) {
		t.Helper()
		before := sentOn(subjects...)
		err := write()
		catchup.SetHeaderBoundsForTest(s, base, line, batch)
		if !errors.Is(err, catchup.ErrHeaderBlockAboveBound) {
			t.Errorf("%s with its bound one byte below its header block answered %v, want the refusal of a header block above its bound", what, err)
		}
		if n := sentOn(subjects...) - before; n != 0 {
			t.Errorf("%s with its bound one byte below its header block sent %d writes of %v, want none", what, n, subjects)
		}
	}
	bucketSubject := func(key string) string { return "$KV." + native.ContextRecordsBucket + "." + key }
	c := r.contextOf(1, rigSession, 0)
	registered := c.registered()

	headKey, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	pair := native.ContextRetirementPair{Seq: registered.Commit.RegistrationSeq, Stream: registered.Commit.RegistrationStream}
	if _, err := catchup.WitnessHeadForTest(ctx, s, c.sid, c.ctx, pair); err != nil {
		t.Fatalf("the witness record at the stated bounds: %v", err)
	}
	witnessed := collectionPresent(t, r, headKey)
	catchup.SetHeaderBoundsForTest(s, headerBlockBytes(witnessed.Header)-1, line, batch)
	refused("a witness record", func() error {
		_, err := catchup.WitnessHeadForTest(ctx, s, c.sid, c.ctx, pair)
		return err
	}, bucketSubject(headKey))
	if h := collectionPresent(t, r, headKey); h.Sequence != witnessed.Sequence {
		t.Errorf("the refused witness record moved the head from %d to %d", witnessed.Sequence, h.Sequence)
	}

	fenced, _ := native.ContextAuthorityKey(c.sid, c.ctx, 5)
	refusedPart, _ := native.ContextAuthorityKey(c.sid, c.ctx, 6)
	if err := catchup.EnsureKeyForTest(ctx, s, c.sid, c.ctx, fenced, []byte("part")); err != nil {
		t.Fatalf("the authority part at the stated bounds: %v", err)
	}
	catchup.SetHeaderBoundsForTest(s, base, headerBlockBytes(collectionPresent(t, r, fenced).Header)-base-1, batch)
	refused("an authority part fenced on the head", func() error {
		return catchup.EnsureKeyForTest(ctx, s, c.sid, c.ctx, refusedPart, []byte("part"))
	}, bucketSubject(refusedPart))

	staging := newChangeID()
	staged, _ := native.ContextStagedKey(c.sid, c.ctx, staging, 0)
	refusedStaged, _ := native.ContextStagedKey(c.sid, c.ctx, staging, 1)
	if err := catchup.EnsureKeyForTest(ctx, s, c.sid, c.ctx, staged, []byte("part")); err != nil {
		t.Fatalf("the staged part at the stated bounds: %v", err)
	}
	catchup.SetHeaderBoundsForTest(s, base, headerBlockBytes(collectionPresent(t, r, staged).Header)-base-1, batch)
	refused("a staged part that names its head", func() error {
		return catchup.EnsureKeyForTest(ctx, s, c.sid, c.ctx, refusedStaged, []byte("part"))
	}, bucketSubject(refusedStaged))

	const stored, refusedTopic = "notifications.test.bound.*.stored", "notifications.test.bound.*.refused"
	follow := func(topic string) error {
		_, err := catchup.ContextPartForTest(ctx, s, c.sid, c.ctx, listenerwire.CatchupVerbFollow, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}}})
		return err
	}
	if err := follow(stored); err != nil {
		t.Fatalf("the text batch at the stated bounds: %v", err)
	}
	storedF, storedW := indexKeysOf(t, c, stored, true)
	largest := 0
	for _, key := range []string{collectionTopic(t, c.ctx, stored), storedF, storedW} {
		largest = max(largest, headerBlockBytes(collectionPresent(t, r, key).Header))
	}
	refusedF, refusedW := indexKeysOf(t, c, refusedTopic, true)
	catchup.SetHeaderBoundsForTest(s, base, line, largest-base-line-1)
	refused("a topic text with its index keys in one batch", func() error { return follow(refusedTopic) },
		bucketSubject(collectionTopic(t, c.ctx, refusedTopic)), bucketSubject(refusedF), bucketSubject(refusedW))

	slotKey, err := native.ContextSlotKey(c.sid)
	if err != nil {
		t.Fatal(err)
	}
	slot := collectionPresent(t, r, slotKey)
	if headerValueOf(slot.Header, "Nats-Batch-Id") == "" {
		t.Fatalf("the slot record at %d carries %v, want the headers of its registration's batch", slot.Sequence, slot.Header)
	}
	d := r.contextOf(1, rigSession, 1)
	catchup.SetHeaderBoundsForTest(s, base, line, headerBlockBytes(slot.Header)-base-1)
	before := sentOn(bucketSubject(slotKey))
	answer, _ := d.admit(d.registerRequest())
	catchup.SetHeaderBoundsForTest(s, base, line, batch)
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Errorf("the registration whose slot record's batch is above its bound was answered %+v, want unavailable", answer)
	}
	if n := sentOn(bucketSubject(slotKey)) - before; n != 0 {
		t.Errorf("the registration whose slot record's batch is above its bound sent %d writes of the slot record, want none", n)
	}
	if h := r.writer.Head(d.sid, d.ctx); h.Value != nil {
		t.Errorf("the registration whose slot record's batch is above its bound left the head %+v, want no registration", h)
	}
}
