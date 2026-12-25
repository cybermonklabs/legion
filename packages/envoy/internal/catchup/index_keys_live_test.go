//go:build natslive

package catchup_test

import (
	"context"
	"strconv"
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

// patternTopic is a topic that holds a * token, so its text has a pattern index key beside its
// follower index key.
const patternTopic = "notifications.test.index.*.batch"

// indexKeysOf are the follower and the pattern index keys of topic's text in c's context, the
// pattern key "" for a topic with no * token.
func indexKeysOf(t *testing.T, c *contextClient, topic string, pattern bool) (follower, patternKey string) {
	t.Helper()
	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatal(err)
	}
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if follower, err = listenerwire.CatchupFollowerIndexKey(digest, ckey); err != nil {
		t.Fatal(err)
	}
	if pattern {
		if patternKey, err = listenerwire.CatchupPatternIndexKey(ckey, digest); err != nil {
			t.Fatal(err)
		}
	}
	return follower, patternKey
}

// requireIndexValues fails t unless follower and pattern, the stored index keys of topic's text in
// c's context, each name c's session and context, and pattern names topic too.
func requireIndexValues(t *testing.T, c *contextClient, topic string, follower, pattern bus.SubjectMessage) {
	t.Helper()
	prefix := "$KV." + native.ContextRecordsBucket + "."
	if sid, ctx, err := listenerwire.DecodeCatchupFollowerIndex(follower.Subject[len(prefix):], follower.Data); err != nil || sid != c.sid || ctx != c.ctx {
		t.Errorf("the follower index key %s holds %q (%v), want the session %s and the context %s", follower.Subject, follower.Data, err, c.sid, c.ctx)
	}
	if sid, ctx, named, err := listenerwire.DecodeCatchupPatternIndex(pattern.Subject[len(prefix):], pattern.Data); err != nil || sid != c.sid || ctx != c.ctx || named != topic {
		t.Errorf("the pattern index key %s holds %q (%v), want the session %s, the context %s and the topic %s", pattern.Subject, pattern.Data, err, c.sid, c.ctx, topic)
	}
}

// requireOneBatch fails t unless msgs, stored messages of the bucket's stream, are one atomic batch,
// whole and in order: at consecutive sequences, under one Nats-Batch-Id, numbered from 1, the last
// alone carrying the commit.
func requireOneBatch(t *testing.T, what string, msgs ...bus.SubjectMessage) {
	t.Helper()
	id := headerValueOf(msgs[0].Header, "Nats-Batch-Id")
	for n, msg := range msgs {
		commit := headerValueOf(msg.Header, "Nats-Batch-Commit")
		if msg.Sequence != msgs[0].Sequence+uint64(n) || id == "" || headerValueOf(msg.Header, "Nats-Batch-Id") != id ||
			headerValueOf(msg.Header, "Nats-Batch-Sequence") != strconv.Itoa(n+1) || (commit != "") != (n == len(msgs)-1) {
			t.Errorf("%s: message %d of %d, %s at %d, carries %v; want sequence %d of the batch %q at %d, the commit on the last alone", what, n+1, len(msgs), msg.Subject, msg.Sequence, msg.Header, n+1, id, msgs[0].Sequence+uint64(n))
		}
	}
}

// requireFencedAt fails t unless each of msgs expected the head key subject head at revision, and
// carries no Nats-Msg-Id and no head-naming header.
func requireFencedAt(t *testing.T, what, head string, revision uint64, msgs ...bus.SubjectMessage) {
	t.Helper()
	for _, msg := range msgs {
		if at := requireFencedOn(t, what+": "+msg.Subject, msg, head, revision); at != revision {
			t.Errorf("%s: %s at %d expects the head at %d, want the revision %d the change read", what, msg.Subject, msg.Sequence, at, revision)
		}
		if ids := msg.Header[jetstream.MsgIDHeader]; len(ids) != 0 {
			t.Errorf("%s: %s carries the Nats-Msg-Id %v, want none", what, msg.Subject, ids)
		}
		if named := headerValueOf(msg.Header, contextHeadHeader); named != "" {
			t.Errorf("%s: %s carries %s %q, want no head-naming header", what, msg.Subject, contextHeadHeader, named)
		}
	}
}

// headDeleteBefore deletes, once, the head key of its context as the collector does, conditional
// on the head's revision, from BucketWriting, just before the replica's append of subject.
type headDeleteBefore struct {
	subject, head string
	revision      uint64
	done          chan error
	r             *rig
	armed         atomic.Bool
}

func (d *headDeleteBefore) writing(_ context.Context, subject string) {
	if !d.armed.Load() || subject != d.subject || !d.armed.CompareAndSwap(true, false) {
		return
	}
	marker := bus.SubjectWrite{Subject: d.head, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
	_, err := (&bus.Client{Conn: d.r.operator}).PublishIfLastSubjectSequence(testnats.Context(d.r.t), catchuptest.ContextRecordsStream, marker, "", d.revision)
	d.done <- err
}

// A follow of a topic that holds a * token stores the topic's text, its follower index key and its
// pattern index key in one atomic batch, at consecutive sequences, each message expecting the head
// key's subject at the revision the follow read, with no Nats-Msg-Id and no head-naming header, each
// index value naming the session and the context of the request subject; a follow's part request
// stores its text with its index keys the same way. A delete of the head key that lands after the
// follow read the head and just before the append of the follower index key refuses the batch
// whole: neither the text nor an index key holds a message.
func TestATopicTextAndItsIndexKeysLandInOneBatchUnderTheHeadFence(t *testing.T) {
	r := newRig(t, rigConfig{})
	deleting := &headDeleteBefore{r: r, done: make(chan error, 1)}
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: deleting.writing}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	head, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}

	revision := headRevision(t, r, c)
	c.followed(patternTopic)
	follower, pattern := indexKeysOf(t, c, patternTopic, true)
	text := collectionPresent(t, r, collectionTopic(t, c.ctx, patternTopic))
	f, w := collectionPresent(t, r, follower), collectionPresent(t, r, pattern)
	requireOneBatch(t, "the follow's text and index keys", text, f, w)
	requireFencedAt(t, "the follow's batch", head, revision, text, f, w)
	if string(text.Data) != patternTopic {
		t.Errorf("the text holds %q, want %q", text.Data, patternTopic)
	}
	requireIndexValues(t, c, patternTopic, f, w)

	const parted = "notifications.test.index.*.part"
	revision = headRevision(t, r, c)
	sendContextPart(c, listenerwire.CatchupVerbFollow, newChangeID(), native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: []byte(parted)})
	follower, pattern = indexKeysOf(t, c, parted, true)
	text = collectionPresent(t, r, collectionTopic(t, c.ctx, parted))
	f, w = collectionPresent(t, r, follower), collectionPresent(t, r, pattern)
	requireOneBatch(t, "the part request's text and index keys", text, f, w)
	requireFencedAt(t, "the part request's batch", head, revision, text, f, w)
	requireIndexValues(t, c, parted, f, w)

	d := r.contextOf(1, rigSession, 1)
	d.registered()
	const refused = "notifications.test.index.*.refused"
	follower, pattern = indexKeysOf(t, d, refused, true)
	deleting.subject, deleting.head, deleting.revision = "$KV."+native.ContextRecordsBucket+"."+follower, catchuptest.HeadKey(t, d.sid, d.ctx), headRevision(t, r, d)
	deleting.armed.Store(true)
	result, refusal := d.followAs(newChangeID(), refused)
	if err := testwait.Receive(t, "the head key's delete before the follower index key's append", deleting.done); err != nil {
		t.Fatalf("delete the head key at %d: %v", deleting.revision, err)
	}
	contextRefusedAs(t, "the follow whose head was deleted before its batch", native.ContextRefusalUnknown, result, refusal)
	for _, key := range []string{collectionTopic(t, d.ctx, refused), follower, pattern} {
		if msg, held := collectionKey(t, r, key); held {
			t.Errorf("the follow whose head was deleted before its batch stored %s at %d, want the batch refused whole", key, msg.Sequence)
		}
	}
}

// A follow of a topic whose text the context already holds, young, stores only the index keys the
// text lacks: a follower index key that holds a deletion marker and a pattern index key whose
// subject holds no message, in one batch fenced on the head at the revision the follow read, each
// naming the session and the context of the request subject. The text keeps its revision.
func TestAFollowOfAStoredTextStoresItsMissingIndexKeys(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	head, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	textKey := collectionTopic(t, c.ctx, patternTopic)
	stored := r.writer.WriteKey(textKey, []byte(patternTopic), 0)
	follower, pattern := indexKeysOf(t, c, patternTopic, true)
	marker := bus.SubjectWrite{Subject: "$KV." + native.ContextRecordsBucket + "." + follower, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
	if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, marker, "", 0); err != nil {
		t.Fatalf("store a deletion marker on %s: %v", follower, err)
	}

	revision := headRevision(t, r, c)
	c.followed(patternTopic)
	if text := collectionPresent(t, r, textKey); text.Sequence != stored {
		t.Errorf("the follow stored the young text again at %d, want it at %d", text.Sequence, stored)
	}
	f, w := collectionPresent(t, r, follower), collectionPresent(t, r, pattern)
	requireOneBatch(t, "the follow's missing index keys", f, w)
	requireFencedAt(t, "the follow's missing index keys", head, revision, f, w)
	requireIndexValues(t, c, patternTopic, f, w)
}

// A follow's part request that finds its topic's text stored stores each index key the text lacks,
// charged, before any manifest (R7: a step of a change, "when it finds the text already stored,
// stores each index key of it that is missing"): in one batch fenced on the head at the revision the
// part read, with the text at its revision and the budget lower by the charge of the index keys. The
// same part sent again stores nothing and pays nothing.
func TestAPartOfAStoredTextStoresItsMissingIndexKeys(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	textKey := collectionTopic(t, c.ctx, patternTopic)
	stored := r.writer.WriteKey(textKey, []byte(patternTopic), 0)
	follower, pattern := indexKeysOf(t, c, patternTopic, true)
	revision, before := headRevision(t, r, c), budgetValue(t, r, c).Balance
	part := native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: []byte(patternTopic)}

	sendContextPart(c, listenerwire.CatchupVerbFollow, newChangeID(), part)
	if text := collectionPresent(t, r, textKey); text.Sequence != stored {
		t.Errorf("the part stored the text again at %d, want it at %d", text.Sequence, stored)
	}
	f, w := collectionPresent(t, r, follower), collectionPresent(t, r, pattern)
	requireOneBatch(t, "the part's missing index keys", f, w)
	requireFencedAt(t, "the part's missing index keys", catchuptest.HeadKey(t, c.sid, c.ctx), revision, f, w)
	requireIndexValues(t, c, patternTopic, f, w)
	charged := before - expectedIndexCost(t, c, patternTopic)
	if got := budgetValue(t, r, c).Balance; got != charged {
		t.Errorf("the part left a balance of %d, want %d: one charge of the two index keys", got, charged)
	}

	last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	sendContextPart(c, listenerwire.CatchupVerbFollow, newChangeID(), part)
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != last {
		t.Errorf("the part sent again moved the bucket's last sequence from %d to %d, want no write", last, after)
	}
}

// With the bucket filled once the follow's charge has landed and just before step 1's batch, which
// stores the topic's text and index keys, the follow answers unavailable with its one-second retry
// at the bucket's refusal of the batch, and neither the text nor an index key holds a message; the
// bucket's last sequence does not move after the fill. Once room frees, the same change commits
// with the text and both index keys.
func TestAFollowWhoseTextBatchAFullBucketRefusesAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	var textSubject string
	var armed atomic.Bool
	type filled struct {
		free   func()
		before uint64
	}
	fills := make(chan filled, 1)
	r.start("a", 0, replicaConfig{env: []string{catchup.LandingWaitSetting + "=" + fullBucketLandingWait.String()}, hooks: catchup.Hooks{
		BucketWriting: func(_ context.Context, subject string) {
			if armed.Load() && subject == textSubject && armed.CompareAndSwap(true, false) {
				free := fillContextRecords(t, r)
				fills <- filled{free: free, before: r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq}
			}
		},
	}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	follower, pattern := indexKeysOf(t, c, patternTopic, true)
	keys := []string{collectionTopic(t, c.ctx, patternTopic), follower, pattern}
	textSubject = "$KV." + native.ContextRecordsBucket + "." + keys[0]

	change := newChangeID()
	armed.Store(true)
	sent := time.Now()
	_, refusal := c.followAs(change, patternTopic)
	unavailableAtOnce(t, "the follow whose batch the full bucket refused", sent, refusal)
	var fill filled
	select {
	case fill = <-fills:
	default:
		t.Fatal("the follow sent no batch of its text's key")
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != fill.before {
		t.Errorf("the follow whose batch the full bucket refused moved the bucket's last sequence from %d to %d", fill.before, after)
	}
	for _, key := range keys {
		if msg, held := collectionKey(t, r, key); held {
			t.Errorf("the follow whose batch the full bucket refused stored %s at %d, want nothing", key, msg.Sequence)
		}
	}

	fill.free()
	result, refusal := c.followAs(change, patternTopic)
	stored(t, "the follow sent again once room freed", result, refusal)
	for _, key := range keys {
		collectionPresent(t, r, key)
	}
}
