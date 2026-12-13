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
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type collectionClock struct{ offset atomic.Int64 }

func (c *collectionClock) now() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }

func (c *collectionClock) advance(d time.Duration) { c.offset.Add(int64(d)) }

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
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{RecordWriting: func(ctx context.Context, subject string) {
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
			}}})
			c := r.contextOf(1, rigSession, 0)
			if !row.registration {
				c.registered()
			}
			const topic = "notifications.test.collect.prepared"
			change := newChangeID()
			verb := listenerwire.CatchupVerbFollow
			request := encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: change, Topics: []string{topic}})
			part := native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}}}
			if row.registration {
				verb = listenerwire.CatchupVerbRegister
				registration := c.registerRequest(topic)
				registration.Change = change
				request = encode(t, registration)
				parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
				if err != nil {
					t.Fatal(err)
				}
				part.Items = append(part.Items, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]})
			}
			collectionPart(c, verb, part)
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
				b := r.start("b", 2, replicaConfig{now: secondClock.now})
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
				if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw); err != nil || answer.Commit.Change != change {
					t.Fatalf("resumed registration = %q, %v", raw, err)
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
	a := r.start("a", 0, replicaConfig{})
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
			touched[digest] = r.storedAt(cut)
			cut = c.unfollowed(topic)
			touched[digest] = r.storedAt(cut)
			if h%12 == 0 {
				result := c.registered(topic)
				touched[digest] = r.storedAt(result.Commit.Seq)
			}
			collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}}})
		}
		collectionPass(t, collector)
		now := time.Now()
		head := r.writer.Head(c.sid, c.ctx)
		ckey, _ := native.ContextCkey(c.sid, c.ctx)
		status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+ckey+".>")
		if err != nil {
			t.Fatal(err)
		}
		for subject := range status.Subjects {
			msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, subject)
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
	keyWrite := a.proxy.Withhold(subject, "")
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
	firstWriteAck := a.proxy.WithholdPublishAck(catchuptest.ContextRecordsStream, status.LastSequence+1)
	defer firstWriteAck.Release()
	keyWrite.Release()
	select {
	case <-firstWriteAck.Held():
	case <-testnats.Context(t).Done():
		t.Fatal("writer did not reach its first durable post-deletion write")
	}
	a.proxy.Cut()
	defer a.proxy.Restore()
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
	firstAck := a.proxy.WithholdPublishAck(catchuptest.ContextRecordsStream, firstRefresh)
	defer firstAck.Release()
	clock.advance(73 * time.Hour)
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{topic}}
	done := collectionAsync(c, listenerwire.CatchupVerbFollow, encode(t, request))
	select {
	case <-firstAck.Held():
	case <-testnats.Context(t).Done():
		t.Fatal("follow did not refresh its old text in step 1")
	}
	stepTwoStore := a.proxy.Withhold("$KV."+native.ContextRecordsBucket+"."+key, topic)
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
		catchup.ReadingAgeSetting + "=1ns",
		catchup.WriterBytesSetting + "=1048576",
	}})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.softlimit")
	c.retired()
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
	before, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	other := r.contextOf(1, rigSession, 1)
	raw := collectionReply(t, collectionAsync(other, listenerwire.CatchupVerbRegister, encode(t, other.registerRequest())))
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

func collectionMultipartRegister(c *contextClient, parts [][]byte, topic string) listenerwire.CatchupRegisterResult {
	c.t.Helper()
	change := newChangeID()
	for n, part := range parts {
		collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{
			Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part,
		}}})
	}
	collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{
		Kind: native.ContextPartTopicText, Bytes: []byte(topic),
	}}})
	digest, err := native.TopicDigest(topic)
	if err != nil {
		c.t.Fatal(err)
	}
	raw := collectionManifest(c, listenerwire.CatchupVerbRegister, native.ContextManifest{
		Change: change, Kind: native.ContextChangeRegistration, Parts: uint64(len(parts)),
		Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}},
	})
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw)
	if err != nil || answer.Commit.Change != change {
		c.t.Fatalf("multipart registration = %q, %v", raw, err)
	}
	return answer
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
