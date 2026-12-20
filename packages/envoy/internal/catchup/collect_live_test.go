//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type collectionClock struct{ offset atomic.Int64 }

func (c *collectionClock) now() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }

func (c *collectionClock) advance(d time.Duration) { c.offset.Add(int64(d)) }

// passClock is time.Now, held at one instant while a collection pass runs. A scaled hour is too
// short for a pass's real duration to count as scaled time.
type passClock struct{ held atomic.Pointer[time.Time] }

func (c *passClock) now() time.Time {
	if held := c.held.Load(); held != nil {
		return *held
	}
	return time.Now()
}

func (c *passClock) hold() time.Time {
	at := time.Now()
	c.held.Store(&at)
	return at
}

func (c *passClock) release() { c.held.Store(nil) }

func collectionTopic(t *testing.T, cid, topic string) string {
	t.Helper()
	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.ContextTopicKey(rigSession, cid, digest)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func collectionKey(t *testing.T, r *rig, key string) (bus.SubjectMessage, bool) {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return msg, true
}

func collectionPresent(t *testing.T, r *rig, key string) bus.SubjectMessage {
	t.Helper()
	msg, held := collectionKey(t, r, key)
	if !held || len(msg.Header["KV-Operation"]) != 0 {
		t.Fatalf("needed key %s = %+v, held %v; want a value", key, msg, held)
	}
	return msg
}

func collectionDeleted(t *testing.T, r *rig, key, ttl string) bus.SubjectMessage {
	t.Helper()
	msg, held := collectionKey(t, r, key)
	if !held || len(msg.Header["KV-Operation"]) != 1 || msg.Header["KV-Operation"][0] != "DEL" || len(msg.Header["Nats-TTL"]) != 1 || msg.Header["Nats-TTL"][0] != ttl {
		t.Fatalf("collected key %s = %+v, held %v; want a TTL %s deletion marker", key, msg, held, ttl)
	}
	if _, exists := msg.Header["Nats-Msg-Id"]; exists {
		t.Fatalf("deletion of %s carries a message id", key)
	}
	return msg
}

func collectionPass(t *testing.T, c *catchup.CollectorForTest) {
	t.Helper()
	if err := c.Pass(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func TestCollectionKeepsTheAcceptedSetAndFollowsAfterEarlierRecordsExpire(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	const aTopic = "notifications.test.collect.a"
	const bTopic = "notifications.test.collect.b"
	const cTopic = "notifications.test.collect.c"
	const dTopic = "notifications.test.collect.d"
	const eTopic = "notifications.test.collect.orphan"
	c.registered(aTopic)
	bSeq := c.followed(bTopic)
	c.followed(cTopic)
	c.unfollowed(aTopic, cTopic)
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(testnats.Context(t), bSeq); err != nil {
		t.Fatal(err)
	}
	r.writer.WriteKey(collectionTopic(t, c.ctx, eTopic), []byte(eTopic), 0)
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	collectionPass(t, collector)
	h := r.writer.Head(rigSession, c.ctx)
	if h.Value == nil || h.Value.Collect == nil {
		t.Fatalf("collection left head %+v; want the registration and a collection record", h)
	}
	c.followed(dTopic)
	h = r.writer.Head(rigSession, c.ctx)
	bDigest, _ := native.TopicDigest(bTopic)
	if !slices.Contains(h.Value.Follows, bDigest) || len(h.Value.Follows) != 2 {
		t.Fatalf("follow after B's expired record lost the head's follows: %+v", h.Value.Follows)
	}
	for _, topic := range []string{aTopic, bTopic, dTopic} {
		collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
	}
	for _, topic := range []string{cTopic, eTopic} {
		collectionDeleted(t, r, collectionTopic(t, c.ctx, topic), "72h")
	}
}

func TestCollectionProtectsARecentlyTouchedTextOutsideTheAcceptedSet(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	const topic = "notifications.test.collect.recent"
	c.followed(topic)
	c.unfollowed(topic)
	key := collectionTopic(t, c.ctx, topic)
	before := collectionPresent(t, r, key)
	clock.advance(49 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{Refresh: time.Hour, Delete: 72 * time.Hour}))
	after := collectionPresent(t, r, key)
	if after.Sequence <= before.Sequence {
		t.Fatalf("recently touched text revision = %d, want a refresh after %d", after.Sequence, before.Sequence)
	}
}

func TestCollectionDeletesRetiredKeysAfterItsRecordAndTheHeadLast(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.retired")
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	attempt, err := collector.Read(testnats.Context(t), rigSession, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := attempt.Prepare(testnats.Context(t), false); err != nil {
		t.Fatal(err)
	}
	if err := attempt.Commit(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collected := r.writer.Head(rigSession, c.ctx)
	if collected.Value == nil || collected.Value.Collect == nil || collected.Value.Collect.Keys != 3 {
		t.Fatalf("collection record = %+v; want the head, authority and text counted", collected)
	}
	r.writer.Landed(rigSession, c.ctx, collected.Revision)
	if err := attempt.Delete(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	headKey, _ := native.ContextHeadKey(rigSession, c.ctx)
	headMarker := collectionDeleted(t, r, headKey, "72h")
	topicMarker := collectionDeleted(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.retired"), "72h")
	authority, _ := native.ContextAuthorityKey(rigSession, c.ctx, 0)
	partMarker := collectionDeleted(t, r, authority, "72h")
	if headMarker.Sequence <= topicMarker.Sequence || headMarker.Sequence <= partMarker.Sequence {
		t.Fatalf("head deletion %d was not last: text %d, authority %d", headMarker.Sequence, topicMarker.Sequence, partMarker.Sequence)
	}
	deleteSeq := r.writer.Landed(rigSession, c.ctx, headMarker.Sequence)
	if collectSeq := r.writer.Landed(rigSession, c.ctx, collected.Revision); deleteSeq <= collectSeq {
		t.Fatalf("head deletion position %d did not follow collection %d", deleteSeq, collectSeq)
	}
	other := r.contextOf(1, rigSession, 1)
	other.registered()
}

func TestCollectionCASLossEndsTheAttemptBeforeAnyDelete(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	const orphan = "notifications.test.collect.cas"
	key := collectionTopic(t, c.ctx, orphan)
	r.writer.WriteKey(key, []byte(orphan), 0)
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	attempt, err := collector.Read(testnats.Context(t), rigSession, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := attempt.Prepare(testnats.Context(t), false); err != nil {
		t.Fatal(err)
	}
	c.followed("notifications.test.collect.winner")
	if err := attempt.Commit(testnats.Context(t)); !catchup.CollectionConflictForTest(err) {
		t.Fatalf("collection CAS = %v, want a lost head revision", err)
	}
	if err := attempt.Delete(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collectionPresent(t, r, key)
}

func TestCollectionDeletesLoseToAChangeAfterTheCollectionRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	const topic = "notifications.test.collect.reclaimed"
	key := collectionTopic(t, c.ctx, topic)
	r.writer.WriteKey(key, []byte(topic), 0)
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	attempt, err := collector.Read(testnats.Context(t), rigSession, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := attempt.Prepare(testnats.Context(t), false); err != nil {
		t.Fatal(err)
	}
	if err := attempt.Commit(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	c.followed(topic)
	before := collectionPresent(t, r, key)
	if err := attempt.Delete(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	after := collectionPresent(t, r, key)
	if before.Sequence != after.Sequence {
		t.Fatalf("late delete replaced the committed follow's text: before %d, after %d", before.Sequence, after.Sequence)
	}
}

func TestCollectionKeepsLostAndASecondCollectorFinishesAnAbandonedCreation(t *testing.T) {
	for _, kind := range []string{"lost", "creation", "creation with landed collect"} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			cid := contextIDOf(t, rigSession, 0)
			if kind == "lost" {
				c := r.contextOf(1, rigSession, 0)
				c.registered()
				h := r.writer.Head(rigSession, cid)
				h.Value.Lost = listenerwire.CatchupLostKept
				r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, *h.Value, h.Revision))
			} else {
				r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0))
			}
			const orphan = "notifications.test.collect.abandoned"
			key := collectionTopic(t, cid, orphan)
			r.writer.WriteKey(key, []byte(orphan), 0)
			clock.advance(73 * time.Hour)
			collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
			if kind == "creation with landed collect" {
				attempt, err := collector.Read(testnats.Context(t), rigSession, cid)
				if err != nil {
					t.Fatal(err)
				}
				if err := attempt.Prepare(testnats.Context(t), false); err != nil {
					t.Fatal(err)
				}
				if err := attempt.Commit(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
				r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
				b := r.start("b", 2, replicaConfig{now: clock.now})
				collector = catchup.NewCollectorForTest(b.service, catchup.CollectionAgesForTest{})
			}
			collectionPass(t, collector)
			collectionDeleted(t, r, key, "72h")
			h := r.writer.Head(rigSession, cid)
			if kind == "lost" {
				if h.Value == nil || h.Value.Lost != listenerwire.CatchupLostKept || h.Value.Collect == nil {
					t.Fatalf("collection lost the loss mark: %+v", h)
				}
			} else if !h.Marker {
				t.Fatalf("abandoned creation survived collection: %+v", h)
			}
		})
	}
}

func TestCollectionMarkersExpireAndRegistrationReplacesAStandingMarker(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{MarkerTTL: "10s"})
	collectionPass(t, collector)
	headKey, _ := native.ContextHeadKey(rigSession, c.ctx)
	marker := collectionDeleted(t, r, headKey, "10s")
	c.registered("notifications.test.collect.registered.again")
	if h := r.writer.Head(rigSession, c.ctx); h.Value == nil || h.Revision <= marker.Sequence {
		t.Fatalf("registration did not replace the standing marker: %+v", h)
	}
	creationFound := false
	for _, record := range r.writer.Records(rigSession, c.ctx) {
		if record.Revision <= marker.Sequence || record.Creation == nil || record.Creation.Collect != nil {
			continue
		}
		created, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, record.Seq)
		if err != nil {
			t.Fatal(err)
		}
		if !created.Time.Before(marker.Time.Add(10 * time.Second)) {
			t.Fatal("registration waited for the head marker to expire instead of replacing its revision")
		}
		creationFound = true
	}
	if !creationFound {
		t.Fatal("registration stored no creation record after the standing marker")
	}
	c.retired()
	collectionPass(t, collector)
	testwait.Until(t, "collection deletion markers to expire", func() (bool, bool) {
		status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".>")
		if err != nil {
			t.Fatal(err)
		}
		for subject := range status.Subjects {
			if subject != native.ContextSyncKeySubject {
				return false, false
			}
		}
		return true, true
	})
}

func TestCollectionRefreshesNeededNonheadKeysWhileOwnersAreStopped(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.refresh")
	head := r.writer.Head(rigSession, c.ctx)
	topic := collectionTopic(t, c.ctx, "notifications.test.collect.refresh")
	authority, _ := native.ContextAuthorityKey(rigSession, c.ctx, 0)
	before := []uint64{collectionPresent(t, r, topic).Sequence, collectionPresent(t, r, authority).Sequence}
	clock.advance(49 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	for i, key := range []string{topic, authority} {
		if after := collectionPresent(t, r, key); after.Sequence <= before[i] || time.Since(after.Time) >= time.Hour {
			t.Fatalf("needed key %s was not stored again: %+v", key, after)
		}
	}
	if after := r.writer.Head(rigSession, c.ctx); after.Revision != head.Revision {
		t.Fatalf("refresh rewrote a head: before %d, after %d", head.Revision, after.Revision)
	}
}

func TestCollectionRunsAgainWithoutAPartitionOwner(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid := contextIDOf(t, rigSession, 0)
	r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0))
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{Refresh: 10 * time.Millisecond, Delete: 20 * time.Millisecond, Every: 10 * time.Millisecond, MarkerTTL: "1s"})
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- collector.Run(ctx) }()
	key, _ := native.ContextHeadKey(rigSession, cid)
	testwait.Until(t, "an owner-independent collection pass after the first", func() (bool, bool) {
		msg, held := collectionKey(t, r, key)
		deleted := held && len(msg.Header["KV-Operation"]) > 0
		return deleted, deleted
	})
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-testnats.Context(t).Done():
		t.Fatal("collector did not stop")
	}
}

func TestCollectionRetiredSourceExpiredRunsBeforeTheTailAnswersUnknown(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.expired.retirement")
	c.retired()
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range r.writer.Records(rigSession, c.ctx) {
		if err := stream.DeleteMsg(testnats.Context(t), record.Seq); err != nil {
			t.Fatal(err)
		}
	}
	clock.advance(73 * time.Hour)
	answer := c.tailCheck()
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnknown || answer.Refusal.RetirementSeq != nil {
		t.Fatalf("expired retirement tail = %+v; want unknown with no position", answer)
	}
	head, _ := native.ContextHeadKey(rigSession, c.ctx)
	collectionDeleted(t, r, head, "72h")
	collectionDeleted(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.expired.retirement"), "72h")
}

func TestCollectionPurgeMarkerIsNotAContextRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	before := len(r.writer.Records(rigSession, c.ctx))
	kv, err := r.js.KeyValue(testnats.Context(t), native.ContextRecordsBucket)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := native.ContextHeadKey(rigSession, c.ctx)
	if err := kv.Purge(testnats.Context(t), key); err != nil {
		t.Fatal(err)
	}
	h := r.writer.Head(rigSession, c.ctx)
	if !h.Marker {
		t.Fatalf("purged head = %+v", h)
	}
	r.writer.Landed(rigSession, c.ctx, h.Revision)
	if records := r.writer.Records(rigSession, c.ctx); len(records) < before+1 {
		t.Fatalf("head purge removed sourced history: before %d, after %d", before, len(records))
	}
	if _, _, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, c.ctx); err != nil {
		t.Fatal(err)
	}
	other := r.contextOf(1, rigSession, 1)
	other.registered()
}

func collectionAttempt(t *testing.T, collector *catchup.CollectorForTest, cid string) *catchup.CollectionAttemptForTest {
	t.Helper()
	attempt, err := collector.Read(testnats.Context(t), rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	if err := attempt.Prepare(testnats.Context(t), false); err != nil {
		t.Fatal(err)
	}
	return attempt
}

func collectionPart(c *contextClient, verb listenerwire.CatchupVerb, request native.ContextPartRequest) {
	c.t.Helper()
	body, err := native.EncodeContextPartRequest(request)
	if err != nil {
		c.t.Fatal(err)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), c.subject(verb), body)
	if err != nil {
		c.t.Fatal(err)
	}
	answer, err := native.DecodeContextPartAnswer(msg.Data)
	if err != nil || answer.Change != request.Change || answer.Stored != uint64(len(request.Items)) {
		c.t.Fatalf("part answer %q = %+v, %v", msg.Data, answer, err)
	}
}

func collectionManifest(c *contextClient, verb listenerwire.CatchupVerb, request native.ContextManifest) []byte {
	c.t.Helper()
	body, err := native.EncodeContextManifest(request)
	if err != nil {
		c.t.Fatal(err)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), c.subject(verb), body)
	if err != nil {
		c.t.Fatal(err)
	}
	return msg.Data
}

func TestCollectionBeforeAManifestAnswersTextMissingThenAcceptsTheRestoredText(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	const topic = "notifications.test.collect.manifest.missing"
	digest, _ := native.TopicDigest(topic)
	change := newChangeID()
	part := native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}}}
	collectionPart(c, listenerwire.CatchupVerbFollow, part)
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	request := native.ContextManifest{Change: change, Kind: native.ContextChangeFollow, Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}}
	raw := collectionManifest(c, listenerwire.CatchupVerbFollow, request)
	refusal, err := native.DecodeContextRefusal(raw)
	if err != nil || refusal.Refused != native.ContextRefusalTextMissing {
		t.Fatalf("manifest after collection = %q, %v; want text_missing", raw, err)
	}
	collectionPart(c, listenerwire.CatchupVerbFollow, part)
	raw = collectionManifest(c, listenerwire.CatchupVerbFollow, request)
	if answer, err := native.DecodeContextCommitAnswer(raw); err != nil || answer.Change != change {
		t.Fatalf("manifest after restoring text = %q, %v", raw, err)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
}

func TestCollectionAnInterruptedRevisionOrHeadReadCannotDeleteACommittedFollow(t *testing.T) {
	for _, stopAfterHead := range []bool{false, true} {
		t.Run(strconv.FormatBool(stopAfterHead), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			b := r.start("b", 2, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered()
			const topic = "notifications.test.collect.stopped"
			key := collectionTopic(t, c.ctx, topic)
			r.writer.WriteKey(key, []byte(topic), 0)
			clock.advance(73 * time.Hour)
			first := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
			attempt, err := first.Read(testnats.Context(t), rigSession, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if stopAfterHead {
				if err := attempt.Prepare(testnats.Context(t), false); err != nil {
					t.Fatal(err)
				}
			}
			c.followed(topic)
			clock.advance(73 * time.Hour)
			collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAgesForTest{}))
			if !stopAfterHead {
				if err := attempt.Prepare(testnats.Context(t), false); err != nil {
					t.Fatal(err)
				}
			}
			err = attempt.Commit(testnats.Context(t))
			if stopAfterHead && !catchup.CollectionConflictForTest(err) {
				t.Fatalf("stopped collection's head CAS = %v, want a revision conflict", err)
			}
			if !stopAfterHead && err != nil {
				t.Fatal(err)
			}
			if err := attempt.Delete(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			collectionPresent(t, r, key)
		})
	}
}

func TestCollectionRetiredHeadDeleteAndAuthorityDeletesLoseToRegistration(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	projects := make([]string, 45000)
	for n := range projects {
		projects[n] = fmt.Sprintf("P%08d", n)
	}
	c := r.contextClient(1, rigSession, "person", projects...)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 3 {
		t.Fatalf("authority fixture has %d parts, want three", len(parts))
	}
	collectionMultipartRegister(c, parts, "notifications.test.collect.old.registration")
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	attempt := collectionAttempt(t, collector, c.ctx)
	if err := attempt.Commit(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collectionMultipartRegister(c, parts, "notifications.test.collect.new.registration")
	registered := r.writer.Head(rigSession, c.ctx)
	if err := attempt.Delete(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	h := r.writer.Head(rigSession, c.ctx)
	if h.Value == nil || h.Revision != registered.Revision || h.Value.Parts != 3 {
		t.Fatalf("late collection deleted a registration: registered %+v, after %+v", registered, h)
	}
	for n := uint64(0); n < h.Value.Parts; n++ {
		key, _ := native.ContextAuthorityKey(rigSession, c.ctx, n)
		if msg := collectionPresent(t, r, key); !bytes.Equal(msg.Data, parts[n]) {
			t.Fatalf("registration's authority part %d changed during collection", n)
		}
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.new.registration"))
	collectionPresent(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.old.registration"))
}

func TestCollectionACommitPreparedBeforeItsRecordRetriesOnTheNewHead(t *testing.T) {
	for _, row := range []struct {
		name                       string
		registration, expire, next bool
	}{
		{name: "follow"},
		{name: "registration", registration: true},
		{name: "expired creation marker", registration: true, expire: true},
		{name: "second collector", registration: true, expire: true, next: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			entered, release := make(chan struct{}), make(chan struct{})
			var armed, tracking atomic.Bool
			var attempts atomic.Int64
			writing := func(ctx context.Context, subject string) {
				if tracking.Load() {
					attempts.Add(1)
				}
				if armed.CompareAndSwap(true, false) {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
			}
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{RecordWriting: writing}})
			c := r.contextOf(1, rigSession, 0)
			if !row.registration {
				c.registered()
			}
			const topic = "notifications.test.collect.prepared"
			change := newChangeID()
			verb := listenerwire.CatchupVerbFollow
			request := encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: change, Topics: []string{topic}})
			part := native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}}}
			var registration listenerwire.CatchupRegisterRequest
			if row.registration {
				verb = listenerwire.CatchupVerbRegister
				parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
				if err != nil {
					t.Fatal(err)
				}
				part.Items = append(part.Items, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]})
			}
			collectionPart(c, verb, part)
			if row.registration {
				first := c.registerRequest(topic)
				registration = acknowledging(first, challenged(t, "the registration over the creation record", c.registerWith(first)).Challenge)
				registration.Change = change
				request = encode(t, registration)
			}
			clock.advance(23 * time.Hour)
			tracking.Store(true)
			armed.Store(true)
			done := collectionAsync(c, verb, request)
			select {
			case <-entered:
			case response := <-done:
				t.Fatalf("change answered before the prepared append: %q, %v", response.body, response.err)
			case <-testnats.Context(t).Done():
				t.Fatal("change did not reach its prepared head append")
			}
			clock.advance(50 * time.Hour)
			collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{MarkerTTL: "1s"})
			if row.next {
				first := collectionAttempt(t, collector, c.ctx)
				if err := first.Commit(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
				r.writer.Landed(c.sid, c.ctx, r.writer.Head(c.sid, c.ctx).Revision)
				secondClock := &collectionClock{}
				b := r.start("b", 2, replicaConfig{now: secondClock.now, hooks: catchup.Hooks{RecordWriting: writing}})
				secondClock.advance(73 * time.Hour)
				collector = catchup.NewCollectorForTest(b.service, catchup.CollectionAgesForTest{MarkerTTL: "1s"})
			}
			collectionPass(t, collector)
			if row.expire {
				head, _ := native.ContextHeadKey(c.sid, c.ctx)
				testwait.Until(t, "the abandoned creation's deletion marker to expire", func() (bool, bool) {
					_, held := collectionKey(t, r, head)
					return !held, !held
				})
			}
			close(release)
			raw := collectionReply(t, done)
			if refusal, err := native.DecodeContextRefusal(raw); err == nil && (refusal.Refused == native.ContextRefusalTextMissing || refusal.Refused == native.ContextRefusalAuthorityMissing) {
				raw = collectionReply(t, collectionAsync(c, verb, request))
			}
			if row.registration {
				// The collection moved the head the acknowledgement bound, so the resumed attempt
				// classifies the new head and answers its challenge, which the library reports and
				// acknowledges in turn.
				challenge, err := native.DecodeContextChallenge(raw)
				if err != nil || challenge.Change != change || challenge.Challenge.Revision == registration.Acknowledges.Revision {
					t.Fatalf("resumed registration = %q, %v; want the challenge of the head the collection left", raw, err)
				}
				again := acknowledging(registration, challenge.Challenge)
				if answer := admitted(t, "the registration acknowledging the new head", c.registerWith(again)); answer.Commit.Change != again.Change {
					t.Fatalf("the registration acknowledging the new head answered %+v", answer.Commit)
				}
			} else if answer, err := native.DecodeContextCommitAnswer(raw); err != nil || answer.Change != change {
				t.Fatalf("resumed follow = %q, %v", raw, err)
			}
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRegistered || attempts.Load() < 2 {
				t.Fatalf("resumed change left %+v, append attempts %d", h, attempts.Load())
			}
			collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
			for n := uint64(0); n < h.Value.Parts; n++ {
				key, _ := native.ContextAuthorityKey(c.sid, c.ctx, n)
				collectionPresent(t, r, key)
			}
		})
	}
}

func TestCollectionAnAbandonedRegistrationInPartsHasAnIdentifiableCreationHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	const topic = "notifications.test.collect.abandoned.part"
	change := newChangeID()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{
		{Kind: native.ContextPartTopicText, Bytes: []byte(topic)},
		{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]},
	}})
	h := r.writer.Head(c.sid, c.ctx)
	if h.Creation == nil || h.Value != nil {
		t.Fatalf("abandoned part request has no identifiable creation head: %+v", h)
	}
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	staged, _ := native.ContextStagedKey(c.sid, c.ctx, change, 0)
	collectionDeleted(t, r, head, "72h")
	collectionDeleted(t, r, staged, "72h")
	collectionDeleted(t, r, collectionTopic(t, c.ctx, topic), "72h")
}

func TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations(t *testing.T) {
	const secondSession = "ses_collect_second"
	r := newRig(t, rigConfig{sessions: []string{secondSession}})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	clients := make([]*contextClient, 0, 8)
	for _, sid := range []string{rigSession, secondSession} {
		for index := range 4 {
			c := r.contextOf(1, sid, index)
			c.registered()
			clients = append(clients, c)
		}
	}
	jobs := make(chan *contextClient, len(clients))
	for _, c := range clients {
		jobs <- c
	}
	close(jobs)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for c := range jobs {
				parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
				if err != nil {
					t.Error(err)
					return
				}
				for n := range 125 {
					cycleTopic := fmt.Sprintf("notifications.test.collect.cycle.%d", n)
					c.followed(cycleTopic)
					c.unfollowed(cycleTopic)
					topic := fmt.Sprintf("notifications.test.collect.registration.%d", n)
					digest, _ := native.TopicDigest(topic)
					change := newChangeID()
					collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{
						{Kind: native.ContextPartTopicText, Bytes: []byte(topic)},
						{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]},
					}})
					raw := collectionManifest(c, listenerwire.CatchupVerbRegister, native.ContextManifest{Change: change, Kind: native.ContextChangeRegistration, Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}, Parts: 1})
					if result, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw); err != nil || result.Commit.Change != change {
						t.Errorf("staged registration %s = %q, %v", change, raw, err)
						return
					}
				}
			}
		}()
	}
	workers.Wait()
	if t.Failed() {
		return
	}
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{MarkerTTL: "1s"}))
	wanted := map[string]bool{}
	for _, c := range clients {
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value == nil {
			t.Fatalf("needed context head disappeared: %s.%s", c.sid, c.ctx)
		}
		head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
		wanted[head] = true
		for n := uint64(0); n < h.Value.Parts; n++ {
			key, _ := native.ContextAuthorityKeySubject(c.sid, c.ctx, n)
			wanted[key] = true
		}
		digest, _ := native.TopicDigest("notifications.test.collect.registration.124")
		key, _ := native.ContextTopicKeySubject(c.sid, c.ctx, digest)
		wanted[key] = true
	}
	testwait.Until(t, "the thousand-cycle garbage and its deletion markers to leave", func() (bool, bool) {
		status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".>")
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		messages := uint64(0)
		for subject, count := range status.Subjects {
			if subject == native.ContextSyncKeySubject {
				continue
			}
			if !wanted[subject] {
				return false, false
			}
			seen++
			messages += count
		}
		if seen == len(wanted) && messages != uint64(len(wanted)) {
			t.Fatalf("needed keys have %d messages, want %d", messages, len(wanted))
		}
		ok := seen == len(wanted)
		return ok, ok
	})
}

func TestCollectionKeepsItsBoundsAcrossA150HourOwnerOutage(t *testing.T) {
	const hour = 300 * time.Millisecond
	r := newRig(t, rigConfig{})
	clock := &passClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{Refresh: 48 * hour, Delete: 72 * hour, MarkerTTL: "20s"})
	touched := map[string]time.Time{}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	for h := range 151 {
		target := started.Add(time.Duration(h) * hour)
		testwait.Until(t, "the next scaled collection hour", func() (bool, bool) {
			due := !time.Now().Before(target)
			return due, due
		})
		if h%6 == 0 {
			topic := fmt.Sprintf("notifications.test.collect.outage.%d", h)
			cut := c.followed(topic)
			digest, _ := native.TopicDigest(topic)
			touched[digest] = commitStoredAt(t, r, cut)
			cut = c.unfollowed(topic)
			touched[digest] = commitStoredAt(t, r, cut)
			if h%12 == 0 {
				result := c.registered(topic)
				touched[digest] = commitStoredAt(t, r, result.Commit.Seq)
			}
			collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}}})
		}
		// The pass and the observations after it judge this hour at the instant the pass began.
		now := clock.hold()
		collectionPass(t, collector)
		clock.release()
		head := r.writer.Head(c.sid, c.ctx)
		ckey, _ := native.ContextCkey(c.sid, c.ctx)
		status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+ckey+".>")
		if err != nil {
			t.Fatal(err)
		}
		for subject := range status.Subjects {
			msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, subject)
			if errors.Is(err, bus.ErrNoMessage) {
				// A marker whose time to live ran out between the two reads holds nothing.
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(msg.Header["KV-Operation"]) != 0 {
				if now.Sub(msg.Time) > 72*hour {
					t.Fatalf("at scaled hour %d, deletion marker %s is %s old", h, subject, now.Sub(msg.Time))
				}
				continue
			}
			suffix := strings.TrimPrefix(subject, "$KV."+native.ContextRecordsBucket+"."+ckey+".")
			needed := strings.HasPrefix(suffix, native.ContextAuthorityKeyToken+".")
			lastNeeded := msg.Time
			if digest, ok := strings.CutPrefix(suffix, native.ContextTopicKeyToken+"."); ok {
				at := touched[digest]
				needed = slices.Contains(head.Value.Follows, digest) || slices.Contains(head.Value.Registration.Accepted, digest) || (!at.IsZero() && now.Sub(at) <= 72*hour)
				if at.After(lastNeeded) {
					lastNeeded = at
				}
			}
			if needed && now.Sub(msg.Time) >= 49*hour {
				t.Fatalf("at scaled hour %d, needed key %s was not refreshed before 49 hours: %s", h, subject, now.Sub(msg.Time))
			}
			if !needed && now.Sub(lastNeeded) > 73*hour {
				t.Fatalf("at scaled hour %d, unneeded key %s exceeded 73 hours: %s", h, subject, now.Sub(lastNeeded))
			}
		}
	}
}

// commitStoredAt is the time ENVOY_NOTIFICATIONS stored the record at seq, which a commit answer
// names as its change's position.
func commitStoredAt(t *testing.T, r *rig, seq uint64) time.Time {
	t.Helper()
	record, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, seq)
	if err != nil {
		t.Fatal(err)
	}
	return record.Time
}

// Another registration of the session confirms every unconfirmed head it counts, so it can confirm
// a registration's head while that registration waits for its own commit's acknowledgement. The
// first registration then finds its change already committed, and answers the pair of its own
// commit with the triple it captured itself. Both contexts are new, so each registration is sent
// acknowledging its context's challenge.
func TestARegistrationWhoseHeadAnotherRegistrationConfirmedAnswersItsOwnPair(t *testing.T) {
	r := newRig(t, rigConfig{})
	var armed atomic.Bool
	entered := make(chan *testnats.Withheld, 1)
	var a *replica
	a = r.start("a", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: func(ctx context.Context, subject string) {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		status, err := (&bus.Client{Conn: r.operator}).StreamStatus(ctx, catchuptest.ContextRecordsStream, "")
		if err != nil {
			t.Error(err)
			close(entered)
			return
		}
		entered <- a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, status.LastSequence+1)
	}}})
	first, second := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	request := acknowledging(first.registerRequest(), challenged(t, "the first registration", first.registerWith(first.registerRequest())).Challenge)
	secondRequest := acknowledging(second.registerRequest(), challenged(t, "the second registration", second.registerWith(second.registerRequest())).Challenge)
	armed.Store(true)
	done := collectionAsync(first, listenerwire.CatchupVerbRegister, encode(t, request))
	var commitAck *testnats.Withheld
	select {
	case commitAck = <-entered:
	case <-testnats.Context(t).Done():
		t.Fatal("the first registration never reached its commit")
	}
	if commitAck == nil {
		t.FailNow()
	}
	defer commitAck.Release()
	select {
	case <-commitAck.Held():
	case <-testnats.Context(t).Done():
		t.Fatal("the first registration's commit was never stored")
	}
	other := collectionAsync(second, listenerwire.CatchupVerbRegister, encode(t, secondRequest))
	testwait.Until(t, "the second registration to confirm the first one's head", func() (*listenerwire.CatchupContextHead, bool) {
		h := r.writer.Head(first.sid, first.ctx)
		return h.Value, h.Value != nil && h.Value.Registration.ID == request.Change && h.Value.Registration.Seq != nil
	})
	commitAck.Release()
	raw := collectionReply(t, done)
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw)
	h := r.writer.Head(first.sid, first.ctx)
	if err != nil || answer.Commit.Change != request.Change || answer.Commit.RegistrationSeq != *h.Value.Registration.Seq || answer.MailboxStreamID == "" {
		t.Fatalf("the first registration = %q, %v; want the result of its own commit at %d", raw, err, *h.Value.Registration.Seq)
	}
	raw = collectionReply(t, other)
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw); err != nil {
		t.Fatalf("the second registration = %q, %v; want its result", raw, err)
	}
}

func TestCollectionHeadDeleteCannotStrandANewOrRewrittenKey(t *testing.T) {
	for _, rewrite := range []bool{false, true} {
		t.Run(strconv.FormatBool(rewrite), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			const oldTopic = "notifications.test.collect.delete.old"
			c.registered(oldTopic)
			c.retired()
			clock.advance(73 * time.Hour)
			collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
			attempt := collectionAttempt(t, collector, c.ctx)
			if err := attempt.Commit(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			headSubject, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
			held := a.proxy.Withhold(headSubject, "KV-Operation: DEL\r\n")
			defer held.Release()
			done := make(chan error, 1)
			go func() { done <- attempt.Delete(testnats.Context(t)) }()
			select {
			case <-held.Held():
			case <-testnats.Context(t).Done():
				t.Fatal("collector never reached the final head deletion")
			}
			topic := "notifications.test.collect.delete.new"
			if rewrite {
				topic = oldTopic
			}
			key := collectionTopic(t, c.ctx, topic)
			prior, present := collectionKey(t, r, key)
			revision := uint64(0)
			if present {
				revision = prior.Sequence
			}
			written := r.writer.WriteKey(key, []byte(topic), revision)
			held.Release()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-testnats.Context(t).Done():
				t.Fatal("final head deletion did not finish")
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Collect == nil {
				t.Fatalf("head deletion stranded key %s at revision %d: %+v", key, written, h)
			}
			if msg := collectionPresent(t, r, key); msg.Sequence != written {
				t.Fatalf("intervening key revision = %d, want %d", msg.Sequence, written)
			}
			collectionPass(t, collector)
			collectionDeleted(t, r, key, "72h")
			head, _ := native.ContextHeadKey(c.sid, c.ctx)
			collectionDeleted(t, r, head, "72h")
		})
	}
}

func TestCollectionRejectsAnInvalidContextWithoutWriting(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	client := &bus.Client{Conn: r.operator}
	before, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).Read(testnats.Context(t), rigSession, "not-a-context"); err == nil {
		t.Fatal("collector accepted an invalid context")
	}
	after, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if before.LastSequence != after.LastSequence {
		t.Fatalf("invalid context wrote the bucket: before %d, after %d", before.LastSequence, after.LastSequence)
	}
}

func TestCollectionAWriterDelayedUntilAfterHeadDeletionCannotLeaveAnOrphan(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	const topic = "notifications.test.collect.delayed.writer"
	key := collectionTopic(t, c.ctx, topic)
	subject := "$KV." + native.ContextRecordsBucket + "." + key
	keyWrite := a.pinned.Withhold(subject, "")
	defer keyWrite.Release()
	body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}}})
	if err != nil {
		t.Fatal(err)
	}
	requestDone := make(chan error, 1)
	go func() {
		_, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbRegister), body)
		requestDone <- err
	}()
	select {
	case <-keyWrite.Held():
	case err := <-requestDone:
		t.Fatalf("part request ended before its first key write: %v", err)
	case <-testnats.Context(t).Done():
		t.Fatal("writer did not pause after its head read")
	}
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{MarkerTTL: "1s"})
	collectionPass(t, collector)
	headKey, _ := native.ContextHeadKey(c.sid, c.ctx)
	headMarker := collectionDeleted(t, r, headKey, "1s")
	status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	firstWriteAck := a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, status.LastSequence+1)
	defer firstWriteAck.Release()
	keyWrite.Release()
	select {
	case <-firstWriteAck.Held():
	case <-testnats.Context(t).Done():
		t.Fatal("writer did not reach its first durable post-deletion write")
	}
	a.proxy.Cut()
	a.pinned.Cut()
	defer a.proxy.Restore()
	defer a.pinned.Restore()
	firstWriteAck.Release()
	testwait.Until(t, "the old head deletion marker to be replaced or expire", func() (bool, bool) {
		msg, held := collectionKey(t, r, headKey)
		gone := !held || msg.Sequence != headMarker.Sequence
		return gone, gone
	})
	secondClock := &collectionClock{}
	b := r.start("b", 2, replicaConfig{now: secondClock.now})
	secondClock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAgesForTest{MarkerTTL: "1s"}))
	if msg, held := collectionKey(t, r, key); held && len(msg.Header["KV-Operation"]) == 0 {
		t.Fatalf("crashed writer left an uncollectible orphan after the head marker expired: %+v", msg)
	}
}

func TestCollectionRestoresAKeyDeletedAfterStepTwoReadIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	const topic = "notifications.test.collect.read.then.deleted"
	key := collectionTopic(t, c.ctx, topic)
	r.writer.WriteKey(key, []byte(topic), 0)
	status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	firstRefresh := status.LastSequence + 1
	firstAck := a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, firstRefresh)
	defer firstAck.Release()
	clock.advance(73 * time.Hour)
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{topic}}
	done := collectionAsync(c, listenerwire.CatchupVerbFollow, encode(t, request))
	select {
	case <-firstAck.Held():
	case <-testnats.Context(t).Done():
		t.Fatal("follow did not refresh its old text in step 1")
	}
	stepTwoStore := a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+key, topic)
	defer stepTwoStore.Release()
	firstAck.Release()
	select {
	case <-stepTwoStore.Held():
	case <-testnats.Context(t).Done():
		t.Fatal("follow did not read its text and attempt step 2's store")
	}
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	collectionDeleted(t, r, key, "72h")
	stepTwoStore.Release()
	raw := collectionReply(t, done)
	if answer, err := native.DecodeContextCommitAnswer(raw); err != nil || answer.Change != request.Change {
		t.Fatalf("follow after its step-2 text was deleted = %q, %v", raw, err)
	}
	collectionPresent(t, r, key)
}

func TestCollectionSettlesItsRecordAndHeadDeleteAtTheSoftLimit(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now, env: []string{
		catchup.NotificationsSoftLimitSetting + "=1048576",
		catchup.ReadingAgeSetting + "=250ms",
		catchup.WriterBytesSetting + "=1048576",
	}})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.softlimit")
	c.retired()
	// The new context's challenge is read before the fill, so the registration at the soft limit is
	// one that writes: its creation record is an ordinary write.
	other := r.contextOf(1, rigSession, 1)
	request := acknowledging(other.registerRequest(), challenged(t, "the new context's registration", other.registerWith(other.registerRequest())).Challenge)
	client := &bus.Client{Conn: r.operator}
	fill := []byte(strings.Repeat("x", 262144))
	for {
		status, err := client.StreamStatus(testnats.Context(t), bus.Stream, "")
		if err != nil {
			t.Fatal(err)
		}
		if status.Bytes >= 1048576 {
			break
		}
		r.writer.Notification(alphaTopic, fill)
	}
	// A reading taken before the fill admits ordinary writes until it is older than τ, 250ms.
	filled := time.Now()
	testwait.Until(t, "the replica's reading from before the fill to pass the reading age", func() (time.Duration, bool) {
		since := time.Since(filled)
		return since, since > 250*time.Millisecond
	})
	before, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	raw := collectionReply(t, collectionAsync(other, listenerwire.CatchupVerbRegister, encode(t, request)))
	if refusal, err := native.DecodeContextRefusal(raw); err != nil || refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("ordinary registration at the soft limit = %q, %v; want unavailable", raw, err)
	}
	after, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if before.LastSequence != after.LastSequence {
		t.Fatal("ordinary registration wrote past the soft limit")
	}
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, head, "72h")
	collectionDeleted(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.softlimit"), "72h")
}

type collectionResponse struct {
	body []byte
	err  error
}

func collectionAsync(c *contextClient, verb listenerwire.CatchupVerb, body []byte) <-chan collectionResponse {
	c.t.Helper()
	ctx, subject := testnats.Context(c.t), c.subject(verb)
	done := make(chan collectionResponse, 1)
	go func() {
		msg, err := c.conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			done <- collectionResponse{err: err}
			return
		}
		done <- collectionResponse{body: msg.Data}
	}()
	return done
}

func collectionReply(t *testing.T, done <-chan collectionResponse) []byte {
	t.Helper()
	select {
	case response := <-done:
		if response.err != nil {
			t.Fatal(response.err)
		}
		return response.body
	case <-testnats.Context(t).Done():
		t.Fatal("context operation did not answer")
		return nil
	}
}

// collectionMultipartRegister registers c in parts, its authority as parts and topic's text, as a
// library does: a manifest answered a challenge is staged and sent again under a new change id with
// acknowledges set to that challenge's binding, at most acknowledgementRounds times.
func collectionMultipartRegister(c *contextClient, parts [][]byte, topic string) listenerwire.CatchupRegisterResult {
	c.t.Helper()
	digest, err := native.TopicDigest(topic)
	if err != nil {
		c.t.Fatal(err)
	}
	var acknowledges *native.ContextBinding
	for range acknowledgementRounds + 1 {
		change := newChangeID()
		for n, part := range parts {
			collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{
				Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part,
			}}})
		}
		collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{
			Kind: native.ContextPartTopicText, Bytes: []byte(topic),
		}}})
		raw := collectionManifest(c, listenerwire.CatchupVerbRegister, native.ContextManifest{
			Change: change, Kind: native.ContextChangeRegistration, Parts: uint64(len(parts)),
			Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}, Acknowledges: acknowledges,
		})
		if challenge, err := native.DecodeContextChallenge(raw); err == nil && challenge.Change == change {
			acknowledges = &challenge.Challenge
			continue
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw)
		if err != nil || answer.Commit.Change != change {
			c.t.Fatalf("multipart registration = %q, %v", raw, err)
		}
		return answer
	}
	c.t.Fatalf("the multipart registration of %s was still challenged after %d acknowledgements", c.ctx, acknowledgementRounds)
	return listenerwire.CatchupRegisterResult{}
}

func TestCollectionTwoReplicasCommitConcurrentChangesExactlyOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	type appendGate struct {
		armed       atomic.Bool
		calls       atomic.Int64
		at, release chan struct{}
	}
	gates := [2]*appendGate{
		{at: make(chan struct{}), release: make(chan struct{})},
		{at: make(chan struct{}), release: make(chan struct{})},
	}
	replicas := make([]*replica, 2)
	for n, gate := range gates {
		replicas[n] = r.start(strconv.Itoa(n), n, replicaConfig{hooks: catchup.Hooks{RecordWriting: func(ctx context.Context, subject string) {
			gate.calls.Add(1)
			if gate.armed.CompareAndSwap(true, false) {
				close(gate.at)
				select {
				case <-gate.release:
				case <-ctx.Done():
				}
			}
		}}})
	}
	c := r.contextOf(1, rigSession, 0)
	registration := c.registered()
	changes := [2]string{newChangeID(), newChangeID()}
	topics := [2]string{"notifications.test.collect.concurrent.a", "notifications.test.collect.concurrent.b"}
	before := gates[0].calls.Load() + gates[1].calls.Load()
	type changeResult struct {
		commit native.ContextCommitAnswer
		err    error
	}
	done := make(chan changeResult, 2)
	ctx := testnats.Context(t)
	for n, gate := range gates {
		gate.armed.Store(true)
		go func() {
			commit, err := catchup.CollectionFollowForTest(ctx, replicas[n].service, c.sid, c.ctx, changes[n], []string{topics[n]})
			done <- changeResult{commit: commit, err: err}
		}()
	}
	for _, gate := range gates {
		select {
		case <-gate.at:
		case <-ctx.Done():
			t.Fatal("both replicas did not reach an append on the same head revision")
		}
	}
	for _, gate := range gates {
		close(gate.release)
	}
	answers := map[string]native.ContextCommitAnswer{}
	for range 2 {
		select {
		case result := <-done:
			if result.err != nil {
				t.Fatal(result.err)
			}
			answers[result.commit.Change] = result.commit
		case <-ctx.Done():
			t.Fatal("a concurrent change did not finish")
		}
	}
	if calls := gates[0].calls.Load() + gates[1].calls.Load() - before; calls < 3 {
		t.Fatalf("concurrent changes made %d append attempts, want a losing append and its retry", calls)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || len(h.Value.Follows) != 2 {
		t.Fatalf("concurrent changes lost a followed topic: %+v", h)
	}
	for _, topic := range topics {
		digest, _ := native.TopicDigest(topic)
		if !slices.Contains(h.Value.Follows, digest) {
			t.Fatalf("head lost concurrent topic %s", topic)
		}
		collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
	}
	counts := map[string]int{}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value == nil {
			continue
		}
		answer, found := answers[record.Value.Change.ID]
		if !found {
			continue
		}
		counts[answer.Change]++
		if record.Seq != answer.Seq {
			t.Fatalf("change %s answered %d, landed at %d", answer.Change, answer.Seq, record.Seq)
		}
		if answer.RegistrationSeq != registration.Commit.RegistrationSeq || answer.RegistrationStream != registration.Commit.RegistrationStream {
			t.Fatalf("concurrent change replaced its registration's original pair: %+v", answer)
		}
	}
	for _, change := range changes {
		if counts[change] != 1 {
			t.Fatalf("change %s landed %d times, want once", change, counts[change])
		}
	}
	if answers[changes[0]].Seq == answers[changes[1]].Seq {
		t.Fatal("concurrent changes did not occupy separate ordered positions")
	}
}

func TestCollectionAfterStoppedReplicasOutliveRetirementRetention(t *testing.T) {
	for _, admission := range []bool{false, true} {
		t.Run(strconv.FormatBool(admission), func(t *testing.T) {
			const retention = 3 * time.Second
			r := newRig(t, rigConfig{store: func(store *topology.Store) {
				if store.Stream != nil && store.Stream.Name == bus.Stream {
					store.Stream.MaxAge = retention
				}
			}})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered("notifications.test.collect.stopped.retirement")
			if admission {
				for index := 1; index < catchuptest.ContextCap; index++ {
					r.contextOf(1, rigSession, index).registered()
				}
			}
			c.retired()
			if err := a.service.Stop(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the retirement's sourced records to expire while every replica is stopped", func() (bool, bool) {
				expired := len(r.writer.Records(c.sid, c.ctx)) == 0
				return expired, expired
			})
			r.start("b", 2, replicaConfig{now: clock.now})
			clock.advance(73 * time.Hour)
			if admission {
				r.contextOf(1, rigSession, catchuptest.ContextCap).registered()
			} else {
				answer := c.tailCheck()
				if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnknown || answer.Refusal.RetirementSeq != nil {
					t.Fatalf("tail after stopped replicas outlived retirement retention = %+v", answer)
				}
			}
			head, _ := native.ContextHeadKey(c.sid, c.ctx)
			collectionDeleted(t, r, head, "72h")
			collectionDeleted(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.stopped.retirement"), "72h")
		})
	}
}

func TestCollectionWaitsForItsOwnRecordBeforeDeletingTheHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now, env: []string{catchup.LandingWaitSetting + "=250ms"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	attempt := collectionAttempt(t, collector, c.ctx)
	pauseHeadSource(t, r, 1)
	defer resumeHeadSource(t, r, 1)
	if err := attempt.Commit(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collected := r.writer.Head(c.sid, c.ctx)
	if collected.Value == nil || collected.Value.Collect == nil {
		t.Fatalf("collector wrote no collection record: %+v", collected)
	}
	if err := attempt.Delete(testnats.Context(t)); !catchup.CollectionLandingWaitForTest(err) {
		t.Fatalf("head deletion with its collection record unlanded = %v; want landing_wait", err)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Revision != collected.Revision {
		t.Fatalf("collector deleted its head before its own record landed: %+v", h)
	}
	resumeHeadSource(t, r, 1)
	r.writer.Landed(c.sid, c.ctx, collected.Revision)
	if err := attempt.Delete(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, head, "72h")
}

func TestCollectionDeletionMarkersLeaveTheBucket(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{MarkerTTL: "1s"}))
	testwait.Until(t, "all collected keys and their deletion markers to leave the bucket", func() (bool, bool) {
		status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".>")
		if err != nil {
			t.Fatal(err)
		}
		for subject := range status.Subjects {
			if subject != native.ContextSyncKeySubject {
				return false, false
			}
		}
		return true, true
	})
}

// A key that a change on another replica stores after the collector's revision read is in no
// candidate set of that attempt, so only the collector's read after its last chosen delete can see
// it: the head key stays, and the next pass collects the key and then the head key.
func TestCollectionHeadDeleteKeepsAKeyStoredAfterItsRevisionRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	b := r.start("b", 2, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.fresh.old")
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	attempt, err := collector.Read(testnats.Context(t), rigSession, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	const topic = "notifications.test.collect.fresh.new"
	answer, err := catchup.ContextPartForTest(testnats.Context(t), b.service, c.sid, c.ctx, listenerwire.CatchupVerbRegister, native.ContextPartRequest{
		Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}},
	})
	if err != nil || answer.Stored != 1 {
		t.Fatalf("the part request on the other replica = %+v, %v; want its text stored", answer, err)
	}
	if err := attempt.Prepare(testnats.Context(t), false); err != nil {
		t.Fatal(err)
	}
	if err := attempt.Commit(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := attempt.Delete(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	key := collectionTopic(t, c.ctx, topic)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Collect == nil {
		t.Fatalf("head deletion stranded key %s: %+v", key, h)
	}
	collectionPresent(t, r, key)
	collectionPass(t, collector)
	collectionDeleted(t, r, key, "72h")
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, head, "72h")
}

// A head key deletion whose acknowledgement is lost is resolved by reading the head key back: the
// collector finds the marker it stored and writes nothing more.
func TestCollectionHeadDeleteWhoseAcknowledgementIsLostIsReadBack(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}), c.ctx)
	if err := attempt.Commit(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.writer.Landed(c.sid, c.ctx, r.writer.Head(c.sid, c.ctx).Revision)
	client := &bus.Client{Conn: r.operator}
	before, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	// The authority part's marker takes the next sequence and the head key's marker the one after.
	headMarker := before.LastSequence + 2
	ack := a.proxy.WithholdPublishAck(catchuptest.ContextRecordsStream, headMarker)
	defer ack.Release()
	done := make(chan error, 1)
	go func() { done <- attempt.Delete(testnats.Context(t)) }()
	select {
	case <-ack.Held():
	case err := <-done:
		t.Fatalf("the collection ended before its head deletion was stored: %v", err)
	case <-testnats.Context(t).Done():
		t.Fatal("the collector never stored its head deletion")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-testnats.Context(t).Done():
		t.Fatal("the collector did not resolve its unacknowledged head deletion")
	}
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	if marker := collectionDeleted(t, r, head, "72h"); marker.Sequence != headMarker {
		t.Fatalf("the head key's marker is at %d, want the unacknowledged one at %d", marker.Sequence, headMarker)
	}
	after, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if after.LastSequence != headMarker {
		t.Fatalf("the collector wrote again after its unacknowledged head deletion: last sequence %d, want %d", after.LastSequence, headMarker)
	}
}

// A store of a context's key whose acknowledgement is lost is resolved by reading the key back:
// the next attempt reads a new G, finds the head key and the key it stored, and stores nothing
// more.
func TestAContextKeyStoreWhoseAcknowledgementIsLostIsReadBack(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	client := &bus.Client{Conn: r.operator}
	before, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	ack := a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, before.LastSequence+1)
	defer ack.Release()
	const topic = "notifications.test.collect.lost.acknowledgement"
	type partResult struct {
		answer native.ContextPartAnswer
		err    error
	}
	done := make(chan partResult, 1)
	go func() {
		answer, err := catchup.ContextPartForTest(testnats.Context(t), a.service, c.sid, c.ctx, listenerwire.CatchupVerbFollow, native.ContextPartRequest{
			Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}},
		})
		done <- partResult{answer, err}
	}()
	select {
	case <-ack.Held():
	case result := <-done:
		t.Fatalf("the part request ended before its key was stored: %+v", result)
	case <-testnats.Context(t).Done():
		t.Fatal("the part request never stored its key")
	}
	select {
	case result := <-done:
		if result.err != nil || result.answer.Stored != 1 {
			t.Fatalf("the part request whose store was not acknowledged = %+v, %v; want its text stored", result.answer, result.err)
		}
	case <-testnats.Context(t).Done():
		t.Fatal("the part request did not resolve its unacknowledged store")
	}
	if msg := collectionPresent(t, r, collectionTopic(t, c.ctx, topic)); msg.Sequence != before.LastSequence+1 {
		t.Fatalf("the text is at %d, want the unacknowledged store at %d", msg.Sequence, before.LastSequence+1)
	}
	after, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if after.LastSequence != before.LastSequence+1 {
		t.Fatalf("the part request stored again after its unacknowledged store: last sequence %d, want %d", after.LastSequence, before.LastSequence+1)
	}
}

// A collector whose read of the context's keys fails after its chosen deletes keeps the head key,
// and a later pass, from new reads, deletes it.
func TestCollectionHeadDeleteAfterAFailedKeyReadKeepsTheHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	attempt := collectionAttempt(t, collector, c.ctx)
	if err := attempt.Commit(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := a.proxy.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, ckey)
	defer read.Release()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- attempt.Delete(ctx) }()
	select {
	case <-read.Held():
	case err := <-done:
		t.Fatalf("the collection ended before its read of the context's keys: %v", err)
	case <-testnats.Context(t).Done():
		t.Fatal("the collector never read the context's keys")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the collection whose read of the context's keys failed answered no error")
		}
	case <-testnats.Context(t).Done():
		t.Fatal("the collection did not end after its read failed")
	}
	read.Release()
	if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Value == nil || h.Value.Collect == nil {
		t.Fatalf("a failed read of the context's keys deleted the head key: %+v", h)
	}
	collectionPass(t, collector)
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, head, "72h")
}

// A change stores again each old text it touches before it commits, a topic it stops following
// included, so a delete the collector chose before the change loses to it: a topic the context
// left more than 72 hours ago is unfollowed again after the collection record, by a request and by
// a manifest.
func TestCollectionDeletesLoseToAnUnfollowThatTouchesTheirText(t *testing.T) {
	for _, manifest := range []bool{false, true} {
		t.Run(strconv.FormatBool(manifest), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered()
			const topic = "notifications.test.collect.unfollowed.again"
			c.followed(topic)
			c.unfollowed(topic)
			clock.advance(73 * time.Hour)
			attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}), c.ctx)
			if err := attempt.Commit(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			key := collectionTopic(t, c.ctx, topic)
			before := collectionPresent(t, r, key)
			if manifest {
				digest, _ := native.TopicDigest(topic)
				change := newChangeID()
				raw := collectionManifest(c, listenerwire.CatchupVerbUnfollow, native.ContextManifest{Change: change, Kind: native.ContextChangeUnfollow, Topics: []native.ContextManifestTopic{{Digest: digest}}})
				if answer, err := native.DecodeContextCommitAnswer(raw); err != nil || answer.Change != change {
					t.Fatalf("the unfollow manifest = %q, %v", raw, err)
				}
			} else {
				c.unfollowed(topic)
			}
			if err := attempt.Delete(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if after := collectionPresent(t, r, key); after.Sequence <= before.Sequence {
				t.Fatalf("the unfollow did not store its old text again: before %d, after %d", before.Sequence, after.Sequence)
			}
		})
	}
}

// headerBlockBytes is the bytes header takes as a stream stores it: NATS/1.0 and CRLF, a line
// "<name>: <value>" and CRLF for each value, and a CRLF.
func headerBlockBytes(header map[string][]string) int {
	size := len("NATS/1.0\r\n") + len("\r\n")
	for name, values := range header {
		for _, value := range values {
			size += len(name) + len(": ") + len(value) + len("\r\n")
		}
	}
	return size
}

// The fenced writes add one fixed-size condition each, Nats-Expected-Last-Sequence beside
// Nats-Expected-Last-Subject-Sequence, to a key's create and refresh and to the head key's TTL
// deletion marker, each naming the sequence just before the one it is stored at. Read back from
// the stores, each stored header block, also with both of its sequences at 20 digits, stays within
// R7's 256 bytes for an unsourced record. The marker's sourced record in ENVOY_NOTIFICATIONS
// carries no condition, since a source strips every Nats-Expected- header, and its header block and
// stored size, also at the native session-id bound and a 20-digit revision, stay within the sourced
// header's 4,608 bytes and the 91,250 bytes a head write is charged at most. The charge the
// collector admits the marker at is at least its stored size, and exceeds it by no more than the
// digits of the largest revision past the marker's own and the 9 bytes the source header's
// cross-account form adds to this rig's direct one.
func TestTheFencedWritesStayWithinTheStoredHeaderAndChargeBounds(t *testing.T) {
	const (
		unsourcedHeaderMax = 256
		sourcedHeaderMax   = 4608
		headChargeMax      = 91250
		largestSequence    = "18446744073709551615"
	)
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	const topic = "notifications.test.collect.measured"
	c.registered(topic)
	key := collectionTopic(t, c.ctx, topic)
	created := collectionPresent(t, r, key)
	clock.advance(25 * time.Hour)
	c.followed(topic)
	refreshed := collectionPresent(t, r, key)
	c.retired()
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	headKey, _ := native.ContextHeadKey(c.sid, c.ctx)
	marker := collectionDeleted(t, r, headKey, "72h")
	if len(created.Data) > listenerwire.CatchupTopicMaxBytes {
		t.Errorf("the topic text holds %d bytes, past %d", len(created.Data), listenerwire.CatchupTopicMaxBytes)
	}
	for _, row := range []struct {
		name      string
		msg       bus.SubjectMessage
		predicate func(uint64) bool
	}{
		{"the text's create", created, func(r uint64) bool { return r == 0 }},
		{"the text's refresh", refreshed, func(r uint64) bool { return r >= created.Sequence && r < refreshed.Sequence }},
		{"the head key's TTL deletion marker", marker, func(r uint64) bool { return r != 0 && r < marker.Sequence }},
	} {
		g, gErr := strconv.ParseUint(headerValueOf(row.msg.Header, "Nats-Expected-Last-Sequence"), 10, 64)
		own, ownErr := strconv.ParseUint(headerValueOf(row.msg.Header, "Nats-Expected-Last-Subject-Sequence"), 10, 64)
		if gErr != nil || ownErr != nil || g != row.msg.Sequence-1 || !row.predicate(own) {
			t.Errorf("%s at %d carries %v; want the stream's last sequence %d before it and its key's own revision", row.name, row.msg.Sequence, row.msg.Header, row.msg.Sequence-1)
		}
		largest := map[string][]string{}
		for name, values := range row.msg.Header {
			largest[name] = values
		}
		largest["Nats-Expected-Last-Sequence"] = []string{largestSequence}
		largest["Nats-Expected-Last-Subject-Sequence"] = []string{largestSequence}
		block, atLargest := headerBlockBytes(row.msg.Header), headerBlockBytes(largest)
		t.Logf("%s: header block %d bytes (%d with 20-digit sequences), stored size %d bytes (%d), headers %v",
			row.name, block, atLargest, softlimit.StoredSize(row.msg.Subject, row.msg.Header, row.msg.Data), softlimit.StoredSize(row.msg.Subject, largest, row.msg.Data), row.msg.Header)
		if atLargest > unsourcedHeaderMax {
			t.Errorf("%s takes a header block of %d bytes at 20-digit sequences, past %d", row.name, atLargest, unsourcedHeaderMax)
		}
	}

	subject, err := native.ContextSubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.Landed(c.sid, c.ctx, marker.Sequence)
	sourced, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, subject)
	if err != nil || headerValueOf(sourced.Header, "KV-Operation") != "DEL" {
		t.Fatalf("the head subject's newest record = %+v, %v; want the deletion marker's", sourced, err)
	}
	for name := range sourced.Header {
		if strings.HasPrefix(name, "Nats-Expected-") {
			t.Errorf("the sourced marker carries %s, which the source strips", name)
		}
	}
	fields := strings.Fields(headerValueOf(sourced.Header, "Nats-Stream-Source"))
	if len(fields) < 2 {
		t.Fatalf("the sourced marker's Nats-Stream-Source is %q", headerValueOf(sourced.Header, "Nats-Stream-Source"))
	}
	sidGrowth := native.NativeSessionIDMaxBytes - len(c.sid)
	revisionGrowth := len(largestSequence) - len(fields[1])
	block := headerBlockBytes(sourced.Header)
	stored := softlimit.StoredSize(sourced.Subject, sourced.Header, sourced.Data)
	admitted, err := catchup.MarkerChargeForTest(a.service, c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	worstBlock := block + sidGrowth + revisionGrowth
	worstStored := stored + uint64(2*sidGrowth+revisionGrowth)
	t.Logf("the sourced deletion marker: header block %d bytes (%d at the session-id bound and a 20-digit revision), stored size %d bytes (%d), admitted at %d bytes, headers %v",
		block, worstBlock, stored, worstStored, admitted, sourced.Header)
	if worstBlock > sourcedHeaderMax {
		t.Errorf("the sourced marker's header block takes %d bytes at the bounds, past %d", worstBlock, sourcedHeaderMax)
	}
	if worstStored > headChargeMax {
		t.Errorf("the sourced marker takes %d stored bytes at the bounds, past %d", worstStored, headChargeMax)
	}
	chargeGrowth := uint64(len(strconv.FormatInt(native.JSONSequenceMax, 10))-len(fields[1])) + 9
	if stored > admitted || admitted-stored > chargeGrowth {
		t.Errorf("the sourced marker takes %d stored bytes and the collector admitted it at %d; want at least the stored size and at most %d more", stored, admitted, chargeGrowth)
	}
}

// headerValueOf is the first value header holds under name, "" for none.
func headerValueOf(header map[string][]string, name string) string {
	if values := header[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}
