//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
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

// staysAfterCollection reports whether subject is a key of envoy_context_records that no collection
// deletes: h.sync, the generation key a pass creates, served, which a replica stores at its start,
// and the rate slot keys q.<i>, which the replicas write.
func staysAfterCollection(subject string) bool {
	key := strings.TrimPrefix(subject, "$KV."+native.ContextRecordsBucket+".")
	_, generation := listenerwire.ParseCatchupGenerationKey(key)
	_, slot := catchup.ParseRateSlotKey(key)
	return generation || slot || subject == native.ContextSyncKeySubject || key == listenerwire.CatchupServedKey
}

// A collection pass skips the rate slot keys as it skips h.sync: with q.0 and q.71 stored more than
// 72 hours before the replica's clock, a whole pass ends with no key it counts as unnamed, and
// neither slot key is written, refreshed or deleted.
func TestACollectionPassSkipsSlotKeysAsItSkipsTheSyncKey(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	// The replica's own slot clock never moves, so the slot keys in the bucket are the test's alone.
	stillSlots := newSlotSeam(catchuptest.NewRunClock().Clock(1))
	a := r.start("a", 0, replicaConfig{now: clock.now, slots: stillSlots.hooks()})
	ctx := testnats.Context(t)
	stored := map[string]uint64{}
	for _, key := range []string{"q.0", "q.71"} {
		ack, err := r.js.Publish(ctx, "$KV."+native.ContextRecordsBucket+"."+key, []byte("another-instance"))
		if err != nil {
			t.Fatalf("store the slot key %s: %v", key, err)
		}
		stored[key] = ack.Sequence
	}
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	for key, sequence := range stored {
		msg, err := catchup.LastBySubject(ctx, r.js, catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
		if err != nil || msg.Sequence != sequence {
			t.Errorf("after a collection pass the slot key %s holds %+v (%v), want its message at %d", key, msg, err, sequence)
		}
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
	registration := r.writer.Head(rigSession, c.ctx).Value.Registration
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
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	collectionPass(t, collector)
	h := r.writer.Head(rigSession, c.ctx)
	if h.Value == nil || h.Value.Collect == nil {
		t.Fatalf("collection left head %+v; want the registration and a collection record", h)
	}
	// B and the fill leave one place below the topic limit: D's follow takes it only while E's live
	// orphan text counts nothing, and a follow after D is refused only while B counts.
	fill := make([]string, listenerwire.CatchupTopicsMax-2)
	for i := range fill {
		fill[i] = fmt.Sprintf("notifications.test.collect.fill.%03d", i)
	}
	c.followed(fill...)
	orphan := orphanText(t, r, c.ctx, eTopic)
	change := newChangeID()
	result, refusal := c.followAs(change, dTopic)
	for range unavailableRetries {
		if refusal == nil || refusal.Refused != native.ContextRefusalUnavailable {
			break
		}
		result, refusal = c.followAs(change, dTopic)
	}
	if result == nil || result.Change != change {
		t.Fatalf("the follow of D, the context's topic %d, with E's orphan text live answered %+v, refusal %+v; want its commit", listenerwire.CatchupTopicsMax, result, refusal)
	}
	h = r.writer.Head(rigSession, c.ctx)
	want := []string{}
	for _, topic := range append([]string{bTopic, dTopic}, fill...) {
		digest, _ := native.TopicDigest(topic)
		want = append(want, digest)
	}
	slices.Sort(want)
	if !slices.Equal(h.Value.Follows, want) {
		eDigest, _ := native.TopicDigest(eTopic)
		t.Fatalf("the follow of D left %d followed digests, E's among them %v; want B, D and the fill, %d", len(h.Value.Follows), slices.Contains(h.Value.Follows, eDigest), len(want))
	}
	if got := h.Value.Registration; got.ID != registration.ID || got.ContextRetirementPair == nil || got.Seq != registration.Seq || got.Stream != registration.Stream ||
		got.Witness == nil || got.Witness.Seq != registration.Witness.Seq || got.Witness.Stream != registration.Witness.Stream {
		t.Fatalf("follow after B's expired record left the registration %+v, want the descriptor %+v with its pair and witness", got, registration)
	}
	const pastLimit = "the follow past the topic limit, B counted"
	revision, before := headRevision(t, r, c), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal = c.followAs(newChangeID(), "notifications.test.collect.past.limit")
	committedNothing(t, r, c, pastLimit, revision, before)
	contextRefusedAs(t, pastLimit, native.ContextRefusalTooManyTopics, result, refusal)
	for _, topic := range []string{aTopic, bTopic, dTopic} {
		collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
	}
	collectionDeleted(t, r, collectionTopic(t, c.ctx, cTopic), "72h")
	collectionPresent(t, r, orphan)
	clock.advance(73 * time.Hour)
	collectionPass(t, collector)
	collectionDeleted(t, r, orphan, "72h")
	collectionPresent(t, r, collectionTopic(t, c.ctx, bTopic))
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
	attempt := collectionAttempt(t, collector, c.ctx)
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collected := r.writer.Head(rigSession, c.ctx)
	if collected.Value == nil || collected.Value.Collect == nil || collected.Value.Collect.Keys != 3 {
		t.Fatalf("collection record = %+v; want the head, authority and text counted", collected)
	}
	r.writer.Landed(rigSession, c.ctx, collected.Revision)
	if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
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

// A write of the head key that lands between the fourth step's read of it and its collection record
// refuses the record, and the step deletes nothing.
func TestCollectionCASLossEndsTheAttemptBeforeAnyDelete(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	hold := newBucketHold()
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketWriting: hold.writing}})
	t.Cleanup(hold.end)
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	const orphan = "notifications.test.collect.cas"
	key := collectionTopic(t, c.ctx, orphan)
	r.writer.WriteKey(key, []byte(orphan), 0)
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
	attempt := collectionAttempt(t, collector, c.ctx)
	hold.arm(catchuptest.HeadKey(t, c.sid, c.ctx))
	done := make(chan error, 1)
	go func() { done <- attempt.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the collection record's append", hold.reached)
	c.followed("notifications.test.collect.winner")
	hold.end()
	if err := testwait.Receive(t, "the collection step's end", done); !catchup.CollectionConflictForTest(err) {
		t.Fatalf("collection CAS = %v, want a lost head revision", err)
	}
	if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collectionPresent(t, r, key)
}

// A change that stores again a text after the collection record, while the collector's delete of
// that text is in flight, keeps it: the delete is conditional on the revision the step read again.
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
	attempt := collectionAttempt(t, collector, c.ctx)
	deleting := a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+key, "KV-Operation: DEL")
	defer deleting.Release()
	done := make(chan error, 1)
	go func() { done <- attempt.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the collector's delete of the text", deleting.Held())
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Collect == nil {
		t.Fatalf("the collector deletes a text before its collection record: %+v", h)
	}
	c.followed(topic)
	before := collectionPresent(t, r, key)
	deleting.Release()
	if err := testwait.Receive(t, "the collection step's end", done); err != nil {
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
				attempt := collectionAttempt(t, collector, cid)
				if err := attempt.Collect(testnats.Context(t)); err != nil {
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
	const again = "notifications.test.collect.registered.again"
	c.registered(again)
	h := r.writer.Head(rigSession, c.ctx)
	if h.Value == nil || h.Revision <= marker.Sequence || h.Value.Parts == 0 {
		t.Fatalf("registration did not replace the standing marker: %+v", h)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, again))
	for n := uint64(0); n < h.Value.Parts; n++ {
		key, _ := native.ContextAuthorityKey(rigSession, c.ctx, n)
		collectionPresent(t, r, key)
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
			if !staysAfterCollection(subject) {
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

// Collection runs whether or not any partition owner does: the run's first pass meets a creation
// record too young to collect, and the pass that the wait after it starts, with the clock moved 73
// hours, deletes it.
func TestCollectionRunsAgainWithoutAPartitionOwner(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	timers := newPassTimers()
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{PassTimer: timers.hook}})
	cid := contextIDOf(t, rigSession, 0)
	r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0))
	key, _ := native.ContextHeadKey(rigSession, cid)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).Run(ctx) }()
	timers.take(t, "the first pass's hour mark")
	wait := timers.take(t, "the wait after the first pass")
	if msg, held := collectionKey(t, r, key); !held || len(msg.Header["KV-Operation"]) > 0 {
		t.Fatalf("the first pass deleted the young creation record: %+v", msg)
	}
	clock.advance(73 * time.Hour)
	wait.fire <- time.Now()
	timers.take(t, "the second pass's hour mark")
	timers.take(t, "the wait after the second pass")
	collectionDeleted(t, r, key, "72h")
	cancel()
	if err := testwait.Receive(t, "the collection run's end", done); err != nil {
		t.Fatal(err)
	}
}

// A replica runs its own collection passes, on its own schedule, with no partition owner and no
// test driving them: with its passes a second apart and its clock 73 hours ahead, a pass deletes a
// retired context's text and then its head key, and a later pass an abandoned creation record and
// its orphan text written after that.
func TestAReplicasOwnPassesCollectWithNoPartitionOwner(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	startEvery(t, r, "a", 0, time.Second, replicaConfig{now: clock.now})
	collected := func(what, cid, text string) {
		t.Helper()
		head, _ := native.ContextHeadKey(rigSession, cid)
		gone := func() bool {
			msg, held := collectionKey(t, r, text)
			return r.writer.Head(rigSession, cid).Marker && held && len(msg.Header["KV-Operation"]) == 1
		}
		// The passes start a second apart; ten seconds leaves room for passes that a loaded machine
		// stretches.
		if !testwait.Holds(10*time.Second, 50*time.Millisecond, gone) {
			t.Fatalf("the replica's own passes left %s: head %+v", what, r.writer.Head(rigSession, cid))
		}
		collectionDeleted(t, r, head, "72h")
		collectionDeleted(t, r, text, "72h")
	}
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	landedHead(t, r, c)
	clock.advance(73 * time.Hour)
	collected("the context retired more than 72 hours before", c.ctx, collectionTopic(t, c.ctx, alphaTopic))
	cid, orphan := abandonedCreation(t, r, 1)
	collected("the abandoned creation record written after it", cid, orphan)
}

// startEvery is r.start of a replica whose own collection starts a pass every every.
func startEvery(t *testing.T, r *rig, name string, member int, every time.Duration, config replicaConfig) *replica {
	t.Helper()
	proxy := testnats.StartProxy(t, r.cluster.Servers[member].URL(), testnats.ProxyRecordSubjects())
	pinned := testnats.StartProxy(t, r.cluster.Servers[member].URL(), testnats.ProxyRecordSubjects())
	config.hooks.PinnedURLs = []string{pinned.URL()}
	service := catchuptest.NewWith(t, r.cluster, func(c *catchup.Config) {
		c.Now = config.now
		catchup.SetHooks(c, config.hooks)
	}, append([]string{catchup.NATSURLsSetting + "=" + proxy.URL()}, config.env...)...)
	catchup.SetPassEveryForTest(service, every)
	catchuptest.StartService(t, r.cluster, service)
	p := &replica{name: name, proxy: proxy, pinned: pinned, service: service}
	r.replicas.mu.Lock()
	r.replicas.all = append(r.replicas.all, p)
	r.replicas.mu.Unlock()
	return p
}

// A tail check of a retirement whose record aged out collects nothing: past the deletion age, with
// every record of the retired context's subject gone, the first tail check meets a wildcard with no
// record, answers unavailable at once and puts its replica's one sync; once that sync's record lands
// its retry answers the unknown challenge, with no second sync, and leaves the head key and its
// topic's text; the next collection pass deletes both.
func TestATailCheckOfARetirementWhoseRecordAgedOutCollectsNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.expired.retirement")
	c.retired()
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	// Retention takes the oldest records first, so once the retirement's record has aged out no
	// older record of the bucket's source, such as an earlier sync's, is left.
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(native.ContextPrefix+">")); err != nil {
		t.Fatal(err)
	}
	clock.advance(73 * time.Hour)
	head, _ := native.ContextHeadKey(rigSession, c.ctx)
	text := collectionTopic(t, c.ctx, "notifications.test.collect.expired.retirement")
	puts := syncPuts(t, a)
	tailUnavailable(t, "the first tail check of the retirement whose record aged out", c.tailCheck())
	awaitSyncLanded(t, r)
	tailChallenge(t, "the retry once its sync landed", native.ContextChallengeUnknown, c.tailCheck())
	if n := syncPuts(t, a) - puts; n != 1 {
		t.Errorf("the tail checks of the retirement whose record aged out put %d syncs, want their replica's one", n)
	}
	collectionPresent(t, r, head)
	collectionPresent(t, r, text)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	collectionDeleted(t, r, head, "72h")
	collectionDeleted(t, r, text, "72h")
}

// A purge of a head key leaves a marker that no reader takes for a context record: the purge's
// sourced message adds to the head subject's history, the landing wait over the purged head reads no
// record, and another context of the session still registers. A restore of the bucket from a
// snapshot before the purge writes the loss mark on the restored head. While the next epoch lands
// nothing, the head subject's newest record is the earlier epoch's purge marker, above the loss
// mark's revision, which is no restored value: the tail check answers unavailable. Once the loss
// mark lands, it answers the unknown challenge that binds the lost head.
func TestCollectionPurgeMarkerIsNotAContextRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	before := len(r.writer.Records(rigSession, c.ctx))
	snapshot := snapshotBucket(t, r)
	// A write between the snapshot and the purge puts the purge's revision above the loss mark's.
	syncNow(t, r)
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
	if seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, c.ctx); err != nil || stale || seq != 0 {
		t.Fatalf("the purge marker became the head's record: seq %d stale %v error %v", seq, stale, err)
	}
	other := r.contextOf(1, rigSession, 1)
	other.registered()

	stopReplica(t, a)
	previous := r.writer.ContextRecordsIdentity()
	notifications := r.streamInfo(bus.Stream).Config
	epoch := nextHeadEpoch(t, notifications.Sources)
	notifications.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), notifications); err != nil {
		t.Fatal(err)
	}
	restoreStreamFrom(t, r, catchuptest.ContextRecordsStream, snapshot.snapshot)
	restored := r.writer.Head(rigSession, c.ctx)
	if restored.Value == nil || restored.Revision > snapshot.boundary {
		t.Fatalf("the restored head = %+v, want the registration at or below %d", restored, snapshot.boundary)
	}
	lost := *restored.Value
	lost.Lost = listenerwire.CatchupLostKept
	marked := r.writer.WriteHead(rigSession, c.ctx, lost, restored.Revision)
	if marked >= h.Revision {
		t.Fatalf("the loss mark took revision %d, want it below the purge's %d", marked, h.Revision)
	}
	writeBucketRecovery(t, r, previous, snapshot.boundary, epoch)
	attachPausedHeadSource(t, r, epoch, snapshot.boundary+1)
	r.start("after-restore", 1, unlandedReplicaConfig())
	what := "the tail check of the lost head over the purge marker's record"
	tailUnavailable(t, what, c.tailCheck())
	resumeHeadSource(t, r, epoch)
	r.writer.Landed(rigSession, c.ctx, marked)
	what = "the tail check once the loss mark landed"
	bindsHead(t, r, c, what, tailChallenge(t, what, native.ContextChallengeUnknown, c.tailCheck()))
}

// collectionAttempt is a pass of the context cid of rigSession alone through its third step: its
// scan, its proof of the head's landing and its fallback, failing t when a step leaves the context.
func collectionAttempt(t *testing.T, collector *catchup.CollectorForTest, cid string) *catchup.CollectionPassForTest {
	t.Helper()
	p, err := collector.ScanContext(testnats.Context(t), rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Prove(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := p.Fallback(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return p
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

// A pass stopped after its scan, or after its proof of the head, and resumed after a follow of the
// text and another replica's whole pass, decides from what its fourth step reads again: the
// committed follow's text stays.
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
			attempt, err := first.ScanContext(testnats.Context(t), rigSession, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if stopAfterHead {
				if err := attempt.Prove(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
			}
			c.followed(topic)
			clock.advance(73 * time.Hour)
			collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAgesForTest{}))
			if !stopAfterHead {
				if err := attempt.Prove(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
			}
			if err := attempt.Fallback(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if err := attempt.Collect(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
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
	deleting := a.pinned.Withhold("", "KV-Operation: DEL")
	defer deleting.Release()
	done := make(chan error, 1)
	go func() { done <- attempt.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the collector's first key delete", deleting.Held())
	collectionMultipartRegister(c, parts, "notifications.test.collect.new.registration")
	registered := r.writer.Head(rigSession, c.ctx)
	deleting.Release()
	if err := testwait.Receive(t, "the collection step's end", done); err != nil {
		t.Fatal(err)
	}
	if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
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
		name                              string
		registration, expire, next, parts bool
	}{
		{name: "follow"},
		{name: "registration", registration: true},
		{name: "expired creation marker", registration: true, expire: true},
		{name: "expired creation marker, then in parts", registration: true, expire: true, parts: true},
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
			digest, _ := native.TopicDigest(topic)
			change := newChangeID()
			verb := listenerwire.CatchupVerbFollow
			request, err := native.EncodeContextManifest(native.ContextManifest{Change: change, Kind: native.ContextChangeFollow, Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}})
			if err != nil {
				t.Fatal(err)
			}
			part := native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}}}
			authority, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
			if err != nil {
				t.Fatal(err)
			}
			var registration listenerwire.CatchupRegisterRequest
			if row.registration {
				verb = listenerwire.CatchupVerbRegister
				part.Items = append(part.Items, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Bytes: authority[0]})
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
				if err := first.Collect(testnats.Context(t)); err != nil {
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
			// The pass deleted keys the prepared change stored, so it wrote its collection record on
			// the head the change was prepared on: that record refuses the change's commit. A head the
			// pass deleted afterwards keeps the record only in ENVOY_NOTIFICATIONS, where the pass
			// waited for it to land before the delete.
			left := r.writer.Head(c.sid, c.ctx)
			recorded := left.Value != nil && left.Value.Collect != nil || left.Creation != nil && left.Creation.Collect != nil
			if left.Value == nil && left.Creation == nil {
				for _, record := range r.writer.Records(c.sid, c.ctx) {
					recorded = recorded || record.Value != nil && record.Value.Collect != nil || record.Creation != nil && record.Creation.Collect != nil
				}
			}
			if !recorded {
				t.Fatalf("the pass that deleted the prepared change's keys wrote no collection record: head %+v", left)
			}
			if !row.registration {
				// The library's retry of the follow stopped before its commit finds the text the
				// collection deleted missing, stores it again and commits.
				refusal, err := native.DecodeContextRefusal(collectionReply(t, collectionAsync(c, verb, request)))
				if err != nil || refusal.Change != change || refusal.Refused != native.ContextRefusalTextMissing {
					t.Fatalf("the retried follow manifest after the collection = %+v, %v; want text_missing", refusal, err)
				}
				collectionPart(c, verb, part)
				raw := collectionReply(t, collectionAsync(c, verb, request))
				retried, err := native.DecodeContextCommitAnswer(raw)
				if err != nil || retried.Change != change {
					t.Fatalf("the follow manifest after its text was stored again = %q, %v", raw, err)
				}
				close(release)
				raw = collectionReply(t, done)
				if resumed, err := native.DecodeContextCommitAnswer(raw); err != nil || resumed.Change != change || resumed.Seq != retried.Seq {
					t.Fatalf("resumed follow = %q, %v; want the retry's commit at %d", raw, err, retried.Seq)
				}
			} else {
				collected, before := headRevision(t, r, c), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
				fences := publishesOn(t, r, fenceSubject(t, c.sid))
				close(release)
				raw := collectionReply(t, done)
				// The collection moved the head the acknowledgement bound, so the resumed attempt
				// classifies the new head and answers its challenge, which the library reports and
				// acknowledges in turn.
				challenge, err := native.DecodeContextChallenge(raw)
				if err != nil || challenge.Change != change || challenge.Challenge.Reason != native.ContextChallengeUnknown {
					t.Fatalf("resumed registration = %q, %v; want the unknown challenge of the head the collection left", raw, err)
				}
				bindsHead(t, r, c, "the resumed registration's challenge", challenge)
				fencedNothing(t, r, c, "the resumed registration", collected, before, fences, 1)
				if row.parts {
					registeredInParts(t, r, c, authority, topic, challenge.Challenge)
				} else {
					again := acknowledging(registration, challenge.Challenge)
					if answer := admitted(t, "the registration acknowledging the new head", c.registerWith(again)); answer.Commit.Change != again.Change {
						t.Fatalf("the registration acknowledging the new head answered %+v", answer.Commit)
					}
				}
				for _, record := range r.writer.Records(c.sid, c.ctx) {
					if record.Value != nil && record.Value.Change.ID == change {
						t.Errorf("the resumed registration %s committed at %d", change, record.Seq)
					}
				}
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

// registeredInParts sends c's registration of topic in parts with acknowledges set to missing, the
// binding of a head key that holds no value, as a library does: its first part request writes a
// creation record, whose challenge its manifest answers, and the registration in parts that
// acknowledges that later binding, under a new change id, commits.
func registeredInParts(t *testing.T, r *rig, c *contextClient, authority [][]byte, topic string, missing native.ContextBinding) {
	t.Helper()
	digest, _ := native.TopicDigest(topic)
	stage := func(change string) {
		items := []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(topic)}}
		for n, part := range authority {
			items = append(items, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
		}
		collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: items})
	}
	manifest := func(change string, acknowledges native.ContextBinding) []byte {
		request := native.ContextManifest{Change: change, Kind: native.ContextChangeRegistration, Parts: uint64(len(authority)), Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}, Acknowledges: &acknowledges}
		raw := collectionManifest(c, listenerwire.CatchupVerbRegister, request)
		for range unavailableRetries {
			if refusal, err := native.DecodeContextRefusal(raw); err != nil || refusal.Refused != native.ContextRefusalUnavailable {
				break
			}
			raw = collectionManifest(c, listenerwire.CatchupVerbRegister, request)
		}
		return raw
	}
	second := newChangeID()
	stage(second)
	created := r.writer.Head(c.sid, c.ctx)
	if created.Creation == nil || created.Value != nil {
		t.Fatalf("the first part request over the head with no value left %+v, want a creation record", created)
	}
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	fences := publishesOn(t, r, fenceSubject(t, c.sid))
	raw := manifest(second, missing)
	later, err := native.DecodeContextChallenge(raw)
	if err != nil || later.Change != second || later.Challenge.Reason != native.ContextChallengeUnknown || later.Challenge.Revision != created.Revision {
		t.Fatalf("the manifest acknowledging the head with no value = %q, %v; want the unknown challenge of the creation record at %d", raw, err, created.Revision)
	}
	bindsHead(t, r, c, "the manifest acknowledging the head with no value", later)
	fencedNothing(t, r, c, "the manifest acknowledging the head with no value", created.Revision, before, fences, 1)
	third := newChangeID()
	stage(third)
	raw = manifest(third, later.Challenge)
	if result, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw); err != nil || result.Commit.Change != third {
		t.Fatalf("the registration in parts acknowledging the creation record = %q, %v; want its commit", raw, err)
	}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.ID == second {
			t.Errorf("the registration in parts that acknowledged the head with no value committed at %d", record.Seq)
		}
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
	r := newRig(t, rigConfig{sessions: []string{secondSession}, storeRoom: 112 << 20})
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
					manifest := native.ContextManifest{Change: change, Kind: native.ContextChangeRegistration, Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}, Parts: 1}
					raw := collectionManifest(c, listenerwire.CatchupVerbRegister, manifest)
					for range unavailableRetries {
						if refusal, err := native.DecodeContextRefusal(raw); err != nil || refusal.Refused != native.ContextRefusalUnavailable {
							break
						}
						raw = collectionManifest(c, listenerwire.CatchupVerbRegister, manifest)
					}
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
		// A session that holds a head keeps its read-fence key, which its contexts' challenges stored,
		// and its slot record.
		wanted[fenceSubject(t, c.sid)] = true
		wanted[slotSubject(t, c.sid)] = true
	}
	bucketHoldsOnly(t, r, time.Second, wanted)
}

// bucketHoldsOnly waits until the deletion markers' time to live ttl and a margin have passed since
// now, and fails t unless the bucket's stream then holds one message, a value, on each subject of
// wanted, and no subject but those and the ones that stay after collection.
func bucketHoldsOnly(t *testing.T, r *rig, ttl time.Duration, wanted map[string]bool) {
	t.Helper()
	testwait.Span(t, ttl+2*time.Second, "a deletion marker leaves once its time to live has passed, which nothing marks; the margin is the server's lag in expiring it")
	client := &bus.Client{Conn: r.operator}
	status, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".>")
	if err != nil {
		t.Fatal(err)
	}
	seen, messages := 0, uint64(0)
	var unneeded []string
	for subject, count := range status.Subjects {
		switch {
		case staysAfterCollection(subject):
			continue
		case !wanted[subject]:
			unneeded = append(unneeded, fmt.Sprintf("%s (%d)", subject, count))
			continue
		}
		seen++
		messages += count
		msg, err := client.LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, subject)
		if err != nil {
			t.Fatal(err)
		}
		if len(msg.Header["KV-Operation"]) != 0 {
			t.Errorf("needed key %s holds a deletion marker at %d", subject, msg.Sequence)
		}
	}
	if len(unneeded) > 0 {
		slices.Sort(unneeded)
		t.Errorf("%d subjects that no context needs hold messages %s after the markers' time to live, among them %v", len(unneeded), ttl, unneeded[:min(len(unneeded), 5)])
	}
	if seen != len(wanted) || messages != uint64(len(wanted)) {
		t.Errorf("the bucket holds %d of the %d needed keys in %d messages, want one message each", seen, len(wanted), messages)
	}
}

func TestCollectionKeepsItsBoundsAcrossA150HourOwnerOutage(t *testing.T) {
	const hour = 300 * time.Millisecond
	r := newRig(t, rigConfig{})
	clock := &passClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	// A second context registers at hour 0 and retires at hour 30, so its keys go within 74 hours
	// of its retirement, the latest event that touched them.
	const retiringTopic = "notifications.test.collect.outage.retiring"
	retiring := r.contextOf(1, rigSession, 1)
	touched := map[string]time.Time{}
	retiringDigest, _ := native.TopicDigest(retiringTopic)
	touched[retiringDigest] = commitStoredAt(t, r, retiring.registered(retiringTopic).Commit.Seq)
	retiredAt := map[string]time.Time{}
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{Refresh: 48 * hour, Delete: 72 * hour, MarkerTTL: "20s"})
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
		if h == 30 {
			retiredAt[retiring.ctx] = commitStoredAt(t, r, retiring.retired())
		}
		// The pass and the observations after it judge this hour at the instant the pass began.
		now := clock.hold()
		collectionPass(t, collector)
		clock.release()
		for _, k := range []*contextClient{c, retiring} {
			head := r.writer.Head(k.sid, k.ctx)
			retired := !retiredAt[k.ctx].IsZero()
			ckey, _ := native.ContextCkey(k.sid, k.ctx)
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
				needed := !retired && strings.HasPrefix(suffix, native.ContextAuthorityKeyToken+".")
				lastNeeded := msg.Time
				if retiredAt[k.ctx].After(lastNeeded) {
					lastNeeded = retiredAt[k.ctx]
				}
				if digest, ok := strings.CutPrefix(suffix, native.ContextTopicKeyToken+"."); ok {
					at := touched[digest]
					needed = !retired && (slices.Contains(head.Value.Follows, digest) || slices.Contains(head.Value.Registration.Accepted, digest) || (!at.IsZero() && now.Sub(at) <= 72*hour))
					if at.After(lastNeeded) {
						lastNeeded = at
					}
				}
				if needed && now.Sub(msg.Time) >= 50*hour {
					t.Fatalf("at scaled hour %d, needed key %s was not refreshed before 50 hours: %s", h, subject, now.Sub(msg.Time))
				}
				if !needed && now.Sub(lastNeeded) > 74*hour {
					t.Fatalf("at scaled hour %d, unneeded key %s exceeded 74 hours: %s", h, subject, now.Sub(lastNeeded))
				}
			}
		}
	}
	if h := r.writer.Head(retiring.sid, retiring.ctx); !h.Marker {
		t.Errorf("the context retired at scaled hour 30 kept its head to hour 150: %+v", h)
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

// A tail check of a context confirms its registered head, so it can confirm a registration's head
// while that registration waits for its own commit's acknowledgement. The registration then finds
// its change already committed, and answers the pair of its own commit with the triple it captured
// itself. The context is new, so the registration is sent acknowledging its challenge.
func TestARegistrationWhoseHeadATailCheckConfirmedAnswersItsOwnPair(t *testing.T) {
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
		// The commit's batch stores the slot record and then the head, and the stream answers the
		// batch once, with the sequence of its last message.
		entered <- a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, status.LastSequence+2)
	}}})
	c := r.contextOf(1, rigSession, 0)
	request := acknowledging(c.registerRequest(), challenged(t, "the registration", c.registerWith(c.registerRequest())).Challenge)
	armed.Store(true)
	done := collectionAsync(c, listenerwire.CatchupVerbRegister, encode(t, request))
	var commitAck *testnats.Withheld
	select {
	case commitAck = <-entered:
	case <-testnats.Context(t).Done():
		t.Fatal("the registration never reached its commit")
	}
	if commitAck == nil {
		t.FailNow()
	}
	defer commitAck.Release()
	select {
	case <-commitAck.Held():
	case <-testnats.Context(t).Done():
		t.Fatal("the registration's commit was never stored")
	}
	registeredTail(t, "the tail check while the registration's acknowledgement is held", c.tailCheck())
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ID != request.Change || h.Value.Registration.ContextRetirementPair == nil {
		t.Fatalf("the tail check left the head %+v, want the registration %s confirmed", h, request.Change)
	}
	commitAck.Release()
	raw := collectionReply(t, done)
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw)
	h := r.writer.Head(c.sid, c.ctx)
	if err != nil || answer.Commit.Change != request.Change || answer.Commit.RegistrationSeq != h.Value.Registration.Seq || answer.MailboxStreamID == "" {
		t.Fatalf("the registration = %q, %v; want the result of its own commit at %d", raw, err, h.Value.Registration.Seq)
	}
}

// The collector deletes a head key conditional on its collection record's revision alone, after it
// reads every key of the context at the leader. A write of another context's key between those
// reads and the delete refuses nothing: the delete is sent once and lands. A key of the context
// that holds a value at the read, a new one or one written again over its delete marker, keeps the
// head, and the next pass collects the key and then the head. A head written again between the
// reads and the delete refuses it, and the head keeps that write.
func TestCollectionHeadDeleteRestsOnTheCollectionRecordsRevisionAlone(t *testing.T) {
	const oldTopic = "notifications.test.collect.delete.old"
	recorded := func(t *testing.T) (*rig, *replica, *contextClient, *catchup.CollectorForTest, *catchup.CollectionPassForTest) {
		t.Helper()
		r := newRig(t, rigConfig{})
		clock := &collectionClock{}
		a := r.start("a", 0, replicaConfig{now: clock.now})
		c := r.contextOf(1, rigSession, 0)
		c.registered(oldTopic)
		c.retired()
		clock.advance(73 * time.Hour)
		collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
		attempt := collectionAttempt(t, collector, c.ctx)
		if err := attempt.Collect(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		return r, a, c, collector, attempt
	}
	// deleteHeadsHeld runs the attempt's fifth step with its head delete held at the replica's
	// pinned proxy until between has run, and answers how many times it sent the delete.
	deleteHeadsHeld := func(t *testing.T, a *replica, c *contextClient, attempt *catchup.CollectionPassForTest, between func()) int {
		t.Helper()
		headSubject, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
		sent := a.count(t, headSubject)
		held := a.pinned.Withhold(headSubject, "KV-Operation: DEL\r\n")
		defer held.Release()
		done := make(chan error, 1)
		go func() { done <- attempt.DeleteHeads(testnats.Context(t)) }()
		testwait.Receive(t, "the collector's head delete", held.Held())
		between()
		held.Release()
		if err := testwait.Receive(t, "the end of the fifth step", done); err != nil {
			t.Fatal(err)
		}
		return a.count(t, headSubject) - sent
	}
	t.Run("an unrelated write", func(t *testing.T) {
		r, a, c, _, attempt := recorded(t)
		other := collectionTopic(t, contextIDOf(t, rigSession, 1), "notifications.test.collect.delete.unrelated")
		sends := deleteHeadsHeld(t, a, c, attempt, func() { r.writer.WriteKey(other, []byte("unrelated"), 0) })
		head, _ := native.ContextHeadKey(c.sid, c.ctx)
		collectionDeleted(t, r, head, "72h")
		if sends != 1 {
			t.Fatalf("the collector sent its head delete %d times, want once: a write of another context's key refuses nothing", sends)
		}
	})
	for _, row := range []struct{ name, topic string }{{"a new key", "notifications.test.collect.delete.new"}, {"a key written again", oldTopic}} {
		t.Run(row.name, func(t *testing.T) {
			r, _, c, collector, attempt := recorded(t)
			key := collectionTopic(t, c.ctx, row.topic)
			revision := uint64(0)
			if prior, present := collectionKey(t, r, key); present {
				revision = prior.Sequence
			}
			written := r.writer.WriteKey(key, []byte(row.topic), revision)
			if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Collect == nil {
				t.Fatalf("the head was deleted while its key %s held a value at %d: %+v", key, written, h)
			}
			if msg := collectionPresent(t, r, key); msg.Sequence != written {
				t.Fatalf("the key %s is at %d, want the value written at %d", key, msg.Sequence, written)
			}
			collectionPass(t, collector)
			collectionDeleted(t, r, key, "72h")
			head, _ := native.ContextHeadKey(c.sid, c.ctx)
			collectionDeleted(t, r, head, "72h")
		})
	}
	t.Run("a head written again", func(t *testing.T) {
		r, a, c, _, attempt := recorded(t)
		var rewritten uint64
		deleteHeadsHeld(t, a, c, attempt, func() {
			h := r.writer.Head(c.sid, c.ctx)
			rewritten = r.writer.WriteHead(c.sid, c.ctx, *h.Value, h.Revision)
		})
		if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Revision != rewritten {
			t.Fatalf("the head key is %+v after the collector's delete, want the write at %d that came between its reads and its delete", h, rewritten)
		}
	})
}

func TestCollectionRejectsAnInvalidContextWithoutWriting(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	client := &bus.Client{Conn: r.operator}
	before, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).ScanContext(testnats.Context(t), rigSession, "not-a-context"); err == nil {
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
	case response := <-done:
		t.Fatalf("follow answered before its step-1 store of its old text: %q, %v", response.body, response.err)
	case <-testnats.Context(t).Done():
		t.Fatal("follow did not refresh its old text in step 1")
	}
	stepTwoStore := a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+key, topic)
	defer stepTwoStore.Release()
	firstAck.Release()
	select {
	case <-stepTwoStore.Held():
	case response := <-done:
		t.Fatalf("follow answered with no step-2 store of its text: %q, %v", response.body, response.err)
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
	headKeysPresent(t, r, c.sid, c.ctx)
}

func TestCollectionSettlesItsRecordAndHeadDelete(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.settles")
	c.retired()
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, head, "72h")
	collectionDeleted(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.settles"), "72h")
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
			for {
				commit, err := catchup.CollectionFollowForTest(ctx, replicas[n].service, c.sid, c.ctx, changes[n], []string{topics[n]})
				// The other replica's write between this replica's classification reads makes them
				// inconsistent, which R7 answers unavailable; a client sends the change again under
				// its id.
				if refusal, refused := catchup.RefusalOf(err); refused && refusal.Code == listenerwire.CatchupRefusalUnavailable && ctx.Err() == nil {
					continue
				}
				done <- changeResult{commit: commit, err: err}
				return
			}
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
			b := r.start("b", 2, replicaConfig{now: clock.now})
			clock.advance(73 * time.Hour)
			head, _ := native.ContextHeadKey(c.sid, c.ctx)
			if admission {
				r.contextOf(1, rigSession, catchuptest.ContextCap).registered()
				collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAgesForTest{}))
			} else {
				waits := landingWaitsOf(t, b, "tail_check")
				tailUnavailable(t, "the first tail check after stopped replicas outlived retirement retention", c.tailCheck())
				awaitSyncLanded(t, r)
				tailChallenge(t, "the retry once its sync landed", native.ContextChallengeUnknown, c.tailCheck())
				collectionPresent(t, r, head)
				collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAgesForTest{}))
				if got := landingWaitsOf(t, b, "tail_check") - waits; got != 2 {
					t.Errorf("the tail checks and the pass after them counted %d landing waits under tail_check, want the two tail checks' two", got)
				}
			}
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
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collected := r.writer.Head(c.sid, c.ctx)
	if collected.Value == nil || collected.Value.Collect == nil {
		t.Fatalf("collector wrote no collection record: %+v", collected)
	}
	if err := attempt.DeleteHeads(testnats.Context(t)); !catchup.CollectionLandingWaitForTest(err) {
		t.Fatalf("head deletion with its collection record unlanded = %v; want landing_wait", err)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Revision != collected.Revision {
		t.Fatalf("collector deleted its head before its own record landed: %+v", h)
	}
	resumeHeadSource(t, r, 1)
	r.writer.Landed(c.sid, c.ctx, collected.Revision)
	if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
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
	bucketHoldsOnly(t, r, time.Second, nil)
}

// A key that a change on another replica stores after the collector's scan is in no candidate set
// of that pass, so only the collector's read before its head delete can see it: the head key stays,
// and the next pass collects the key and then the head key.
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
	attempt, err := collector.ScanContext(testnats.Context(t), rigSession, c.ctx)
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
	for _, step := range []func(context.Context) error{attempt.Prove, attempt.Fallback, attempt.Collect, attempt.DeleteHeads} {
		if err := step(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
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
// collector finds the marker it stored and writes nothing more but the deletes of the session's
// read-fence key, which the registration's challenge stored, and of its slot record, which go with
// the session's last head.
func TestCollectionHeadDeleteWhoseAcknowledgementIsLostIsReadBack(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}), c.ctx)
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.writer.Landed(c.sid, c.ctx, r.writer.Head(c.sid, c.ctx).Revision)
	client := &bus.Client{Conn: r.operator}
	before, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	// The fourth step stored the authority part's marker, so the head key's marker takes the next
	// sequence.
	headMarker := before.LastSequence + 1
	ack := a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, headMarker)
	defer ack.Release()
	done := make(chan error, 1)
	go func() { done <- attempt.DeleteHeads(testnats.Context(t)) }()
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
	fence := collectionDeleted(t, r, fenceKeyOf(t, c.sid), "72h")
	slotKey, err := native.ContextSlotKey(c.sid)
	if err != nil {
		t.Fatal(err)
	}
	slot := collectionDeleted(t, r, slotKey, "72h")
	if after.LastSequence != headMarker+2 || fence.Sequence != headMarker+1 || slot.Sequence != headMarker+2 {
		t.Fatalf("the collector wrote again after its unacknowledged head deletion: last sequence %d, the read-fence key's delete at %d and the slot record's at %d, want %d, %d and %d", after.LastSequence, fence.Sequence, slot.Sequence, headMarker+2, headMarker+1, headMarker+2)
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

// A collector whose read of the context's keys fails before its head delete keeps the head key, and
// a later pass, from new reads, deletes it.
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
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := a.pinned.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, ckey)
	defer read.Release()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- attempt.DeleteHeads(ctx) }()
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
// left more than 72 hours ago is unfollowed again while the collector's delete of its text is in
// flight, by a request and by a manifest.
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
			key := collectionTopic(t, c.ctx, topic)
			deleting := a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+key, "KV-Operation: DEL")
			defer deleting.Release()
			done := make(chan error, 1)
			go func() { done <- attempt.Collect(testnats.Context(t)) }()
			testwait.Receive(t, "the collector's delete of the text", deleting.Held())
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
			deleting.Release()
			if err := testwait.Receive(t, "the collection step's end", done); err != nil {
				t.Fatal(err)
			}
			if after := collectionPresent(t, r, key); after.Sequence <= before.Sequence {
				t.Fatalf("the unfollow did not store its old text again: before %d, after %d", before.Sequence, after.Sequence)
			}
			headKeysPresent(t, r, c.sid, c.ctx)
		})
	}
}

// headKeysPresent fails t unless every text and authority part that the head of context cid of
// session sid names holds a value.
func headKeysPresent(t *testing.T, r *rig, sid, cid string) {
	t.Helper()
	h := r.writer.Head(sid, cid)
	if h.Value == nil {
		t.Fatalf("the head of %s.%s is %+v, want a commit", sid, cid, h)
	}
	for _, digest := range h.Value.Follows {
		text, err := native.ContextTopicKey(sid, cid, digest)
		if err != nil {
			t.Fatal(err)
		}
		collectionPresent(t, r, text)
	}
	for n := range h.Value.Parts {
		part, err := native.ContextAuthorityKey(sid, cid, n)
		if err != nil {
			t.Fatal(err)
		}
		collectionPresent(t, r, part)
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

// The fenced stores of a topic text, an authority part and a read fence each carry the head key's
// subject and its revision as their expectation, no expectation of the bucket stream's last sequence
// and no Envoy-Context-Head: read back from the stores, each header block, its revision at 20
// digits, stays within R7's 256 bytes and the expectation's line of at most 2,048 bytes, also at the
// session-id bound of 1,905 bytes. A staged part names its head key's subject in
// Envoy-Context-Head, and its block stays within the same bound at the session-id bound. The head
// a registration writes in its slot record's batch, read back at the session-id bound, carries the
// batch's headers, and its block stays within the 512 bytes of a message in a batch, every number
// in it at 20 digits. The head key's TTL deletion marker expects its own key at the collection
// record's revision alone, and its block stays within the 256 bytes of an unsourced record, as does
// the block of each other value catch-up stores, every number in it at 20 digits: a registration's
// confirmation, a follow's and a retirement's head, a creation record, a staged part at this rig's
// session id and a fallback sync. The marker's sourced record in ENVOY_NOTIFICATIONS carries no
// condition, since a source strips every Nats-Expected- header, and its header block and stored
// size, also at the native session-id bound and a 20-digit revision, stay within the sourced
// header's 4,608 bytes and the 91,250 bytes a head write is charged at most.
func TestTheFencedWritesStayWithinTheStoredHeaderAndChargeBounds(t *testing.T) {
	const (
		unsourcedHeaderMax = 256
		batchHeaderMax     = 512
		sourcedHeaderMax   = 4608
		headChargeMax      = 91250
		largestSequence    = "18446744073709551615"
	)
	longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	r := newRig(t, rigConfig{sessions: []string{longest}})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	const topic = "notifications.test.collect.measured"
	c.registered(topic)
	headKey, _ := native.ContextHeadKey(c.sid, c.ctx)
	headSubject, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
	registered := collectionPresent(t, r, headKey)
	authority, _ := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	authorityPart := collectionPresent(t, r, authority)
	long := r.contextClient(1, longest, "person", catchuptest.CopyProject)
	longHeadKey, _ := native.ContextHeadKey(long.sid, long.ctx)
	// The bucket keeps one message a key, so the registration's confirmation is held until the head
	// its slot record's batch wrote has been read back.
	confirmation := a.pinned.Withhold(catchuptest.HeadKey(t, long.sid, long.ctx), `"stream":"`+r.writer.RegistrationStream()+`"`)
	longRequest := long.registerRequest(topic)
	longChallenge := challenged(t, "the registration at the session-id bound", long.registerWith(longRequest))
	longAnswer := askContextAsync[listenerwire.CatchupRegisterResult](long, listenerwire.CatchupVerbRegister, encode(t, acknowledging(longRequest, longChallenge.Challenge)))
	testwait.Receive(t, "the confirmation of the registration at the session-id bound", confirmation.Held())
	batchHead := collectionPresent(t, r, longHeadKey)
	confirmation.Release()
	if got := testwait.Receive(t, "the registration at the session-id bound", longAnswer); got.err != nil || got.answer.Result == nil {
		t.Fatalf("the registration at the session-id bound was answered %+v, %v; want a result", got.answer, got.err)
	}
	longHead, _ := native.ContextHeadKeySubject(long.sid, long.ctx)
	digest, _ := native.TopicDigest(topic)
	longTextKey, _ := native.ContextTopicKey(long.sid, long.ctx, digest)
	longAuthorityKey, _ := native.ContextAuthorityKey(long.sid, long.ctx, 0)
	longText, longAuthority := collectionPresent(t, r, longTextKey), collectionPresent(t, r, longAuthorityKey)
	fenced := func(c *contextClient) bus.SubjectMessage {
		if _, err := catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "unknown"); err != nil {
			t.Fatalf("the read fence of %s: %v", c.ctx, err)
		}
		return collectionPresent(t, r, fenceKeyOf(t, c.sid))
	}
	fence, longFence := fenced(c), fenced(long)
	longParts, err := listenerwire.EncodeCatchupAuthorityParts(long.sid, long.scope, false, long.projects)
	if err != nil {
		t.Fatal(err)
	}
	longStaging := newChangeID()
	collectionPart(long, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: longStaging, Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: longParts[0]}}})
	longStagedKey, _ := native.ContextStagedKey(long.sid, long.ctx, longStaging, 0)
	longStaged := collectionPresent(t, r, longStagedKey)
	other := r.contextOf(1, rigSession, 1)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(other.sid, other.scope, false, other.projects)
	if err != nil {
		t.Fatal(err)
	}
	staging := newChangeID()
	collectionPart(other, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: staging, Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}}})
	otherHead, _ := native.ContextHeadKey(other.sid, other.ctx)
	otherHeadSubject, _ := native.ContextHeadKeySubject(other.sid, other.ctx)
	creation := collectionPresent(t, r, otherHead)
	stagedKey, _ := native.ContextStagedKey(other.sid, other.ctx, staging, 0)
	staged := collectionPresent(t, r, stagedKey)
	key := collectionTopic(t, c.ctx, topic)
	created := collectionPresent(t, r, key)
	clock.advance(25 * time.Hour)
	c.followed(topic)
	refreshed := collectionPresent(t, r, key)
	followed := collectionPresent(t, r, headKey)
	c.retired()
	retired := collectionPresent(t, r, headKey)
	landedHead(t, r, c)
	// With the head subjects' records gone, only the pass's fallback sync proves the retired head.
	dropContextRecords(t, r)
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	marker := collectionDeleted(t, r, headKey, "72h")
	synced := collectionPresent(t, r, native.ContextSyncKey)
	if len(created.Data) > listenerwire.CatchupTopicMaxBytes {
		t.Errorf("the topic text holds %d bytes, past %d", len(created.Data), listenerwire.CatchupTopicMaxBytes)
	}
	for _, row := range []struct {
		name string
		msg  bus.SubjectMessage
		head string
	}{
		{"the text's create", created, headSubject},
		{"the text's refresh", refreshed, headSubject},
		{"the authority part", authorityPart, headSubject},
		{"the text at the session-id bound", longText, longHead},
		{"the authority part at the session-id bound", longAuthority, longHead},
		{"the read fence", fence, headSubject},
		{"the read fence at the session-id bound", longFence, longHead},
	} {
		if at := requireFencedOn(t, row.name, row.msg, row.head, 1); at >= row.msg.Sequence {
			t.Errorf("%s at %d expects the head at %d, not one before it", row.name, row.msg.Sequence, at)
		}
		if named := headerValueOf(row.msg.Header, contextHeadHeader); named != "" {
			t.Errorf("%s carries %s %q, want no head-naming header on a store fenced on the head", row.name, contextHeadHeader, named)
		}
		largest := map[string][]string{}
		for name, values := range row.msg.Header {
			largest[name] = values
		}
		largest[jetstream.ExpectedLastSubjSeqHeader] = []string{largestSequence}
		block, atLargest := headerBlockBytes(row.msg.Header), headerBlockBytes(largest)
		t.Logf("%s: header block %d bytes (%d with a 20-digit revision), headers %v", row.name, block, atLargest, row.msg.Header)
		if atLargest > fencedHeaderMax {
			t.Errorf("%s takes a header block of %d bytes at a 20-digit revision, past %d", row.name, atLargest, fencedHeaderMax)
		}
	}
	for _, row := range []struct {
		name string
		msg  bus.SubjectMessage
		head string
	}{
		{"the staged part", staged, otherHeadSubject},
		{"the staged part at the session-id bound", longStaged, longHead},
	} {
		if named := headerValueOf(row.msg.Header, contextHeadHeader); named != row.head {
			t.Errorf("%s at %d carries %v, want %s naming %s", row.name, row.msg.Sequence, row.msg.Header, contextHeadHeader, row.head)
		}
		largest := map[string][]string{}
		for name, values := range row.msg.Header {
			largest[name] = values
		}
		largest[jetstream.ExpectedLastSubjSeqHeader] = []string{largestSequence}
		if block := headerBlockBytes(largest); block > fencedHeaderMax {
			t.Errorf("%s takes a header block of %d bytes at a 20-digit revision, past %d", row.name, block, fencedHeaderMax)
		}
	}
	own, ownErr := strconv.ParseUint(headerValueOf(marker.Header, jetstream.ExpectedLastSubjSeqHeader), 10, 64)
	if ownErr != nil || own == 0 || own >= marker.Sequence || headerValueOf(marker.Header, jetstream.ExpectedLastSeqHeader) != "" || headerValueOf(marker.Header, jetstream.ExpectedLastSubjSeqSubjHeader) != "" {
		t.Errorf("the head key's TTL deletion marker at %d carries %v; want its own key's revision before it alone", marker.Sequence, marker.Header)
	}
	largestMarker := map[string][]string{}
	for name, values := range marker.Header {
		largestMarker[name] = values
	}
	largestMarker[jetstream.ExpectedLastSubjSeqHeader] = []string{largestSequence}
	if block := headerBlockBytes(largestMarker); block > unsourcedHeaderMax {
		t.Errorf("the head key's TTL deletion marker takes a header block of %d bytes at a 20-digit revision, past %d", block, unsourcedHeaderMax)
	}
	for _, row := range []struct {
		name string
		msg  bus.SubjectMessage
	}{
		{"the registration's confirmation", registered},
		{"the follow's head", followed},
		{"the retirement's head", retired},
		{"the creation record", creation},
		{"the staged part", staged},
		{"the fallback sync", synced},
	} {
		if !strings.HasPrefix(row.msg.Subject, "$KV."+native.ContextRecordsBucket+".") {
			t.Errorf("%s is stored on %s, want a key of %s", row.name, row.msg.Subject, native.ContextRecordsBucket)
		}
		largest := map[string][]string{}
		for name, values := range row.msg.Header {
			largest[name] = values
			if _, err := strconv.ParseUint(headerValueOf(row.msg.Header, name), 10, 64); err == nil {
				largest[name] = []string{largestSequence}
			}
		}
		block, atLargest := headerBlockBytes(row.msg.Header), headerBlockBytes(largest)
		t.Logf("%s: header block %d bytes (%d with every number at 20 digits), headers %v", row.name, block, atLargest, row.msg.Header)
		if atLargest > unsourcedHeaderMax {
			t.Errorf("%s takes a header block of %d bytes with every number at 20 digits, past %d", row.name, atLargest, unsourcedHeaderMax)
		}
	}
	if headerValueOf(batchHead.Header, "Nats-Batch-Id") == "" {
		t.Errorf("the head of the registration at the session-id bound at %d carries %v, want its slot record's batch's headers", batchHead.Sequence, batchHead.Header)
	}
	largestBatch := map[string][]string{}
	for name, values := range batchHead.Header {
		largestBatch[name] = values
		if _, err := strconv.ParseUint(headerValueOf(batchHead.Header, name), 10, 64); err == nil {
			largestBatch[name] = []string{largestSequence}
		}
	}
	batchBlock, batchAtLargest := headerBlockBytes(batchHead.Header), headerBlockBytes(largestBatch)
	t.Logf("the head in the slot record's batch at the session-id bound: header block %d bytes (%d with every number at 20 digits), headers %v", batchBlock, batchAtLargest, batchHead.Header)
	if batchAtLargest > batchHeaderMax {
		t.Errorf("the head in the slot record's batch at the session-id bound takes a header block of %d bytes with every number at 20 digits, past %d", batchAtLargest, batchHeaderMax)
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
	stored := catchuptest.StoredSize(sourced.Subject, sourced.Header, sourced.Data)
	worstBlock := block + sidGrowth + revisionGrowth
	worstStored := stored + uint64(2*sidGrowth+revisionGrowth)
	t.Logf("the sourced deletion marker: header block %d bytes (%d at the session-id bound and a 20-digit revision), stored size %d bytes (%d), headers %v",
		block, worstBlock, stored, worstStored, sourced.Header)
	if worstBlock > sourcedHeaderMax {
		t.Errorf("the sourced marker's header block takes %d bytes at the bounds, past %d", worstBlock, sourcedHeaderMax)
	}
	if worstStored > headChargeMax {
		t.Errorf("the sourced marker takes %d stored bytes at the bounds, past %d", worstStored, headChargeMax)
	}
}

// headerValueOf is the first value header holds under name, "" for none.
func headerValueOf(header map[string][]string, name string) string {
	if values := header[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// collectionWaits is how many landing waits replica a has counted under every path, its
// collector's among them.
func collectionWaits(t *testing.T, a *replica) int64 {
	t.Helper()
	var waits int64
	for _, path := range []string{"step2", "tail_check", "retirement", "collector"} {
		waits += landingWaitsOf(t, a, path)
	}
	return waits
}

// collectorWaits is how many landing waits replica a has counted under its collector's path.
func collectorWaits(t *testing.T, a *replica) int64 {
	t.Helper()
	return landingWaitsOf(t, a, "collector")
}

// waitedAtMostTwice fails t unless replica a counted at most two landing waits under its
// collector's path since collectorWaits read before, around the pass that what names.
func waitedAtMostTwice(t *testing.T, a *replica, what string, before int64) {
	t.Helper()
	if waits := collectorWaits(t, a) - before; waits > 2 {
		t.Errorf("%s counted %d landing waits under collector, want at most two", what, waits)
	}
}

// passCollector is replica a's collection at R7's ages.
func passCollector(a *replica) *catchup.CollectorForTest {
	return catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
}

// orphanText stores now the text of topic under the context cid of rigSession, a text no commit
// names, and answers its key.
func orphanText(t *testing.T, r *rig, cid, topic string) string {
	t.Helper()
	key := collectionTopic(t, cid, topic)
	r.writer.WriteKey(key, []byte(topic), 0)
	return key
}

// abandonedCreation writes the creation record of the context of index index of rigSession, as a
// registration in parts that never sends its manifest leaves it, and an orphan text under it, and
// answers the context and the text's key.
func abandonedCreation(t *testing.T, r *rig, index int) (string, string) {
	t.Helper()
	cid := contextIDOf(t, rigSession, index)
	r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0)
	return cid, orphanText(t, r, cid, fmt.Sprintf("notifications.test.collect.abandoned.%d", index))
}

// landedHead waits until the value of c's head key has landed, and answers it.
func landedHead(t *testing.T, r *rig, c *contextClient) catchuptest.StoredHead {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx)
	r.writer.Landed(c.sid, c.ctx, h.Revision)
	return h
}

// headMarked fails t unless the head key of context cid of rigSession holds a TTL deletion marker.
func headMarked(t *testing.T, r *rig, cid string) {
	t.Helper()
	key, err := native.ContextHeadKey(rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	collectionDeleted(t, r, key, "72h")
}

// dropContextRecords deletes from ENVOY_NOTIFICATIONS every record of a head subject and of the sync
// subject, as their age does, so no read of the stream proves that a head landed.
func dropContextRecords(t *testing.T, r *rig) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	client := &bus.Client{Conn: r.operator}
	for from := uint64(1); ; {
		msg, err := client.NextBySubject(testnats.Context(t), bus.Stream, native.ContextPrefix+">", from)
		if errors.Is(err, bus.ErrNoMessage) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.DeleteMsg(testnats.Context(t), msg.Sequence); err != nil {
			t.Fatal(err)
		}
		from = msg.Sequence + 1
	}
}

// A pass waits at most twice and, after a wait that times out, waits no more, yet collects what its
// second step proved: with the source paused, five abandoned creation heads that never landed join
// the fallback, whose sync cannot land; the pass still deletes the old text of a registration proved
// before the pause, and writes the collection record of a retirement proved before it, whose head it
// keeps with no second wait. Once the source resumes, the next pass collects the rest.
func TestAPassWaitsAtMostTwiceAndGoesOnAfterAWaitTimesOut(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	config := unlandedReplicaConfig()
	config.now = clock.now
	a := r.start("a", 0, config)
	proved := r.contextOf(1, rigSession, 0)
	proved.registered(alphaTopic)
	orphan := orphanText(t, r, proved.ctx, "notifications.test.collect.waits.orphan")
	retired := r.contextOf(1, rigSession, 1)
	retired.registered(betaTopic)
	retired.retired()
	landedHead(t, r, proved)
	landedHead(t, r, retired)
	pauseHeadSource(t, r, 1)
	defer resumeHeadSource(t, r, 1)
	unproved := map[string]string{}
	for index := 2; index < 7; index++ {
		cid, key := abandonedCreation(t, r, index)
		unproved[cid] = key
	}
	clock.advance(73 * time.Hour)
	collector := passCollector(a)
	before := collectionWaits(t, a)
	collectionPass(t, collector)
	if waits := collectionWaits(t, a) - before; waits != 1 {
		t.Errorf("the pass whose fallback sync timed out counted %v landing waits, want that wait alone", waits)
	}
	collectionDeleted(t, r, orphan, "72h")
	collectionDeleted(t, r, collectionTopic(t, retired.ctx, betaTopic), "72h")
	if h := r.writer.Head(retired.sid, retired.ctx); h.Value == nil || h.Value.Collect == nil {
		t.Errorf("the pass left the proved retirement's head %+v, want its collection record", h)
	}
	for cid, key := range unproved {
		collectionPresent(t, r, key)
		if h := r.writer.Head(rigSession, cid); h.Creation == nil || h.Creation.Collect != nil {
			t.Errorf("the pass wrote over the unproved creation head of %s: %+v", cid, h)
		}
	}
	resumeHeadSource(t, r, 1)
	before = collectionWaits(t, a)
	collectionPass(t, collector)
	if waits := collectionWaits(t, a) - before; waits > 2 {
		t.Errorf("the pass after the source resumed counted %v landing waits, want at most two", waits)
	}
	headMarked(t, r, retired.ctx)
	for cid, key := range unproved {
		collectionDeleted(t, r, key, "72h")
		headMarked(t, r, cid)
	}
}

// A due head whose own record has left ENVOY_NOTIFICATIONS, in a quiet bucket whose only due work is
// its retired context's old text (case 26a): no read proves the head, so the pass's fallback sync, a
// settling write, proves it, and the pass collects the text and the head.
func TestTheFallbackSyncProvesADueHeadAndThePassCollects(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	landedHead(t, r, c)
	dropContextRecords(t, r)
	synced, _ := collectionKey(t, r, native.ContextSyncKey)
	clock.advance(73 * time.Hour)
	before := collectionWaits(t, a)
	collectionPass(t, passCollector(a))
	if waits := collectionWaits(t, a) - before; waits > 2 {
		t.Errorf("the pass counted %v landing waits, want at most two", waits)
	}
	if sync, held := collectionKey(t, r, native.ContextSyncKey); !held || sync.Sequence <= synced.Sequence {
		t.Errorf("the pass stored no fallback sync: h.sync holds %+v, %v, before %d", sync, held, synced.Sequence)
	}
	collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), "72h")
	headMarked(t, r, c.ctx)
}

// A replica that wrote the collection record of an abandoned creation head and deleted its keys,
// but stopped before its head delete, leaves a head younger than the scan's 48-hour cutoff (case
// 26b): the next pass, on another replica, meets it by the head-key read past that cutoff and deletes
// it, with no wait of 48 or 72 hours.
func TestTheNextPassDeletesAHeadLeftWithItsCollectionRecordPastTheScanCutoff(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	b := r.start("b", 2, replicaConfig{})
	cid, key := abandonedCreation(t, r, 0)
	r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
	clock.advance(73 * time.Hour)
	before := collectorWaits(t, a)
	first, err := passCollector(a).Scan(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func(context.Context) error{first.Prove, first.Fallback, first.Collect} {
		if err := step(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	waitedAtMostTwice(t, a, "the first replica's pass", before)
	collectionDeleted(t, r, key, "72h")
	if h := r.writer.Head(rigSession, cid); h.Creation == nil || h.Creation.Collect == nil {
		t.Fatalf("the first replica left the head %+v, want its collection record", h)
	}
	before = collectorWaits(t, b)
	collectionPass(t, passCollector(b))
	waitedAtMostTwice(t, b, "the next pass", before)
	headMarked(t, r, cid)
}

// The source stops after the keys of contexts it stored are due, and resumes 18 hours later (case
// 26c): the first pass of the outage deletes the old text of a registration proved before it and the
// texts of a due retirement, whose collection record cannot land, so each pass of the outage keeps
// that head, waiting at most twice; the first pass after the source resumes deletes it.
func TestProvedContextsLoseTheirKeysOnTimeThroughASourceOutageAndTheirHeadsAfterIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	config := unlandedReplicaConfig()
	config.now = clock.now
	a := r.start("a", 0, config)
	proved := r.contextOf(1, rigSession, 0)
	proved.registered(alphaTopic)
	orphan := orphanText(t, r, proved.ctx, "notifications.test.collect.outage.orphan")
	retired := r.contextOf(1, rigSession, 1)
	retired.registered(betaTopic)
	retired.retired()
	landedHead(t, r, proved)
	landedHead(t, r, retired)
	pauseHeadSource(t, r, 1)
	defer resumeHeadSource(t, r, 1)
	clock.advance(73 * time.Hour)
	collector := passCollector(a)
	for hour := range 18 {
		before := collectionWaits(t, a)
		collectionPass(t, collector)
		if waits := collectionWaits(t, a) - before; waits > 2 {
			t.Errorf("the pass %d hours into the outage counted %v landing waits, want at most two", hour, waits)
		}
		if hour == 0 {
			collectionDeleted(t, r, orphan, "72h")
			collectionDeleted(t, r, collectionTopic(t, retired.ctx, betaTopic), "72h")
		}
		if h := r.writer.Head(retired.sid, retired.ctx); h.Marker || h.Value == nil || h.Value.Collect == nil {
			t.Fatalf("the pass %d hours into the outage left the retirement's head %+v, want its collection record kept", hour, h)
		}
		clock.advance(time.Hour)
	}
	resumeHeadSource(t, r, 1)
	collectionPass(t, collector)
	headMarked(t, r, retired.ctx)
}

// A context written every few minutes still loses its due text (case 26d): its head moves between
// the scan and the second step, and again between the second step and the fourth, which proves the
// newer head by its own record and decides from it.
func TestAContextWrittenEveryFewMinutesStillLosesItsDueText(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	orphan := orphanText(t, r, c.ctx, "notifications.test.collect.busy.orphan")
	clock.advance(73 * time.Hour)
	before := collectorWaits(t, a)
	p, err := passCollector(a).Scan(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range []string{betaTopic, gammaTopic} {
		clock.advance(5 * time.Minute)
		c.followed(topic)
		if err := p.Prove(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Fallback(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	clock.advance(5 * time.Minute)
	c.unfollowed(betaTopic)
	if err := p.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	waitedAtMostTwice(t, a, "the pass across the context's writes", before)
	collectionDeleted(t, r, orphan, "72h")
	collectionPresent(t, r, collectionTopic(t, c.ctx, gammaTopic))
	collectionPresent(t, r, collectionTopic(t, c.ctx, betaTopic))
}

// After a restore of ENVOY_NOTIFICATIONS alone, which attaches the next epoch's consumer (case 26g),
// a pass proves by reads the head a follow wrote after it, whose record came through that consumer:
// its epoch is read from the consumer the source names, not from the bucket's recovery chain, which
// names none. The pass makes no landing wait and deletes the context's old text.
func TestAPassAfterANotificationsRestoreProvesLandingThroughTheSourcesConsumer(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	config := recoveryReplicaConfig()
	config.now = clock.now
	a := r.start("a", 0, config)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	landedHead(t, r, c)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-notifications-recovery", PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID: "notifications-after-restore", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	catchuptest.AttachHeadSource(t, r.cluster, 2, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+1)
	c.followed(betaTopic)
	landedHead(t, r, c)
	orphan := orphanText(t, r, c.ctx, "notifications.test.collect.restored.orphan")
	clock.advance(73 * time.Hour)
	before := collectionWaits(t, a)
	collectionPass(t, passCollector(a))
	if waits := collectionWaits(t, a) - before; waits != 0 {
		t.Errorf("the pass counted %v landing waits, want none: the head's record came through the source's consumer", waits)
	}
	collectionDeleted(t, r, orphan, "72h")
}

// collectionHoldRig is a replica whose context c holds an old text stored below its registration's
// head, on a collection clock 73 hours ahead, so a pass's fourth step writes a collection record on
// that head; its log records go to logs.
func collectionHoldRig(t *testing.T, hooks catchup.Hooks) (*rig, *replica, *contextClient, *logtest.Recorder, string) {
	t.Helper()
	r := newRig(t, rigConfig{})
	logs := &logtest.Recorder{}
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: hooks, logger: slog.New(logs)})
	c := r.contextOf(1, rigSession, 0)
	orphan := orphanText(t, r, c.ctx, "notifications.test.collect.hold.orphan")
	c.registered(alphaTopic)
	landedHead(t, r, c)
	clock.advance(73 * time.Hour)
	return r, a, c, logs, orphan
}

// keptLossMark fails t unless the head of c is lost, the loss mark at revision.
func keptLossMark(t *testing.T, r *rig, c *contextClient, revision uint64, what string) {
	t.Helper()
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != revision || h.Value == nil || h.Value.Lost != listenerwire.CatchupLostKept {
		t.Errorf("%s left the head %+v, want its loss mark at %d", what, h, revision)
	}
}

// A writer hold with a restore of the bucket across a collection pass's fourth step on one context
// (case 26k). In the first run the step reads the head and the bucket's identity on the replica's
// pinned connection and is held before its collection record; the restore ends one revision below
// the head and writes its loss mark at the head's revision, and the hold ends with that connection
// gone. The held record answers bus.ErrConnectionEnded or bus.ErrUnacknowledged, is never sent on
// the reconnecting connection, and the head keeps its loss mark; the next pass reads it again on the
// replica's next pinned connection, and its collection record keeps lost. In the second run the hold
// falls between the second step's proof and the fourth step, which reads the bucket's new identity
// and leaves the context.
func TestACollectionStepAcrossAWriterHoldEndsWithItsPinnedConnection(t *testing.T) {
	t.Run("held before its collection record", func(t *testing.T) {
		hold := newBucketHold()
		r, a, c, logs, _ := collectionHoldRig(t, catchup.Hooks{BucketWriting: hold.writing})
		t.Cleanup(hold.end)
		collector := passCollector(a)
		before := collectorWaits(t, a)
		p := collectionAttempt(t, collector, c.ctx)
		headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
		hold.arm(headKey)
		relayed, storeStart := a.pinned.Relayed(), len(a.subjects(t))
		done := make(chan error, 1)
		go func() { done <- p.Collect(testnats.Context(t)) }()
		testwait.Receive(t, "the collection record's append", hold.reached)
		lost := r.writer.Head(c.sid, c.ctx)
		logged := len(logs.Records())
		writerHold(t, r, c, listenerwire.CatchupLostKept)
		awaitServing(t, r, a)
		hold.end()
		if err := testwait.Receive(t, "the held step's end", done); !errors.Is(err, bus.ErrConnectionEnded) && !errors.Is(err, bus.ErrUnacknowledged) {
			t.Errorf("the held collection record answered %v, want %v or %v", err, bus.ErrConnectionEnded, bus.ErrUnacknowledged)
		}
		if !heldWriteEnded(logs.Records()[logged:]) {
			t.Errorf("the replica logged no step that ended with %v or %v", bus.ErrConnectionEnded, bus.ErrUnacknowledged)
		}
		keptLossMark(t, r, c, lost.Revision, "the held collection record")
		if n := countOf(a.subjects(t)[storeStart:], headKey); n != 0 {
			t.Errorf("the replica published %s %d times on its reconnecting connection, want none", headKey, n)
		}
		waitedAtMostTwice(t, a, "the pass held before its collection record", before)
		before = collectorWaits(t, a)
		collectionPass(t, collector)
		waitedAtMostTwice(t, a, "the next pass", before)
		if got := a.pinned.Relayed(); got != relayed+1 {
			t.Errorf("the pinned proxy relayed %d connections after the next pass and %d before the held step, want one replacement", got, relayed)
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Lost != listenerwire.CatchupLostKept || h.Value.Collect == nil {
			t.Errorf("the next pass left the head %+v, want its collection record keeping lost", h)
		}
	})
	t.Run("held between the proof and the fourth step", func(t *testing.T) {
		r, a, c, _, orphan := collectionHoldRig(t, catchup.Hooks{})
		before := collectorWaits(t, a)
		p := collectionAttempt(t, passCollector(a), c.ctx)
		lost := r.writer.Head(c.sid, c.ctx)
		writerHold(t, r, c, listenerwire.CatchupLostKept)
		awaitServing(t, r, a)
		if err := p.Collect(testnats.Context(t)); err == nil {
			t.Error("the fourth step after the restore answered no error, want the context left to the next pass")
		}
		keptLossMark(t, r, c, lost.Revision, "the fourth step after the restore")
		waitedAtMostTwice(t, a, "the pass across the restore", before)
		collectionPresent(t, r, orphan)
	})
}

// reuseRevisionsFrom makes the bucket's stream again, every proxy of the rig cut meanwhile, from the
// messages it holds below from, each at its own sequence, so the bucket's next write takes revision
// from again, and attaches the next epoch's source from there. restored names the restore in a
// recovery record, which gives the bucket a new identity; otherwise the stream keeps its identity.
func reuseRevisionsFrom(t *testing.T, r *rig, from uint64, restored bool) {
	t.Helper()
	ctx := testnats.Context(t)
	proxies := r.proxies()
	for _, proxy := range proxies {
		proxy.Cut()
	}
	previous := r.writer.ContextRecordsIdentity()
	var below []*jetstream.RawStreamMsg
	for next := uint64(1); next < from; {
		msg, err := catchup.NextBySubject(ctx, r.js, catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".>", next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("read the bucket from %d: %v", next, err)
		}
		if msg.Sequence >= from {
			break
		}
		below = append(below, msg)
		next = msg.Sequence + 1
	}
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	notifications := r.streamInfo(bus.Stream).Config
	epoch := nextHeadEpoch(t, notifications.Sources)
	notifications.Sources = nil
	if _, err := r.js.UpdateStream(ctx, notifications); err != nil {
		t.Fatalf("take the source off %s: %v", bus.Stream, err)
	}
	if err := r.js.DeleteStream(ctx, catchuptest.ContextRecordsStream); err != nil {
		t.Fatalf("delete %s: %v", catchuptest.ContextRecordsStream, err)
	}
	r.cluster.AwaitMetaApplied(t)
	stream, err := r.js.CreateStream(ctx, config)
	if err != nil {
		t.Fatalf("make %s again: %v", catchuptest.ContextRecordsStream, err)
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
	next := uint64(1)
	for _, msg := range below {
		for ; next < msg.Sequence; next++ {
			storeBelowHead(t, r, &natsgo.Msg{Subject: holdFiller}, next)
		}
		// A slot record stored by a batch keeps the batch's headers, which its store again does not
		// repeat, as writerHold's does not.
		header := natsgo.Header{}
		for name, values := range msg.Header {
			if !strings.HasPrefix(name, "Nats-Expected") && !strings.HasPrefix(name, "Nats-Batch-") && name != jetstream.MsgIDHeader {
				header[name] = values
			}
		}
		storeBelowHead(t, r, &natsgo.Msg{Subject: msg.Subject, Header: header, Data: msg.Data}, next)
		next++
	}
	for ; next < from; next++ {
		storeBelowHead(t, r, &natsgo.Msg{Subject: holdFiller}, next)
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSubject(holdFiller)); err != nil {
		t.Fatalf("purge %s: %v", holdFiller, err)
	}
	if restored {
		writeBucketRecovery(t, r, previous, from-1, epoch)
	}
	catchuptest.AttachHeadSource(t, r.cluster, epoch, from)
	for _, proxy := range proxies {
		proxy.Restore()
	}
}

// A writer hold that makes the bucket again with reused revisions falls between a pass's scan and
// its work on one context, and a text the scan found old is stored again at its reused revision
// with a young value (case 26m). The rig's server stamps every stored time with the wall clock, so
// the collection clock steps back two hours after the scan: the text the scan read was 73 hours
// old, and its new value is 71. After a restore, whose new identity the fourth step reads, the step
// leaves the context; when the stream keeps its identity, the step reads the key's revision and
// stored time again and keeps the young text. Either way the text stays.
func TestAKeyStoredYoungAtAReusedRevisionIsNotDeleted(t *testing.T) {
	for _, restored := range []bool{true, false} {
		t.Run(fmt.Sprintf("restored-%t", restored), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			config := recoveryReplicaConfig()
			config.now = clock.now
			a := r.start("a", 0, config)
			c := r.contextOf(1, rigSession, 0)
			c.registered(alphaTopic)
			landedHead(t, r, c)
			const topic = "notifications.test.collect.reused.orphan"
			key := orphanText(t, r, c.ctx, topic)
			old := collectionPresent(t, r, key)
			clock.advance(73 * time.Hour)
			before := collectorWaits(t, a)
			p := collectionAttempt(t, passCollector(a), c.ctx)
			reuseRevisionsFrom(t, r, old.Sequence, restored)
			young := []byte(topic)
			if revision := r.writer.WriteKey(key, young, 0); revision != old.Sequence {
				t.Fatalf("the young text took revision %d, want the reused %d", revision, old.Sequence)
			}
			awaitServing(t, r, a)
			clock.advance(-2 * time.Hour)
			storeStart, pinnedStart := len(a.subjects(t)), len(a.pinnedSubjects(t))
			keyRead := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
			defer keyRead.Release()
			done := make(chan error, 1)
			go func() { done <- p.Collect(testnats.Context(t)) }()
			if !restored {
				select {
				case <-keyRead.Held():
				case err := <-done:
					t.Fatalf("the fourth step ended (%v) with no read of the key's revision and stored time on its pinned connection", err)
				case <-testnats.Context(t).Done():
					t.Fatal("the fourth step did not read the key again")
				}
				keyRead.Release()
			}
			err := testwait.Receive(t, "the fourth step's end", done)
			if restored && err == nil {
				t.Error("the fourth step after a restore answered no error, want the context left to the next pass")
			}
			if !restored && err != nil {
				t.Fatal(err)
			}
			if countOf(a.pinnedSubjects(t)[pinnedStart:], "$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream) == 0 {
				t.Error("the fourth step did not read the bucket's identity on its pinned connection")
			}
			for _, subject := range a.subjects(t)[storeStart:] {
				if storageRead(subject) && strings.Contains(subject, catchuptest.ContextRecordsStream) {
					t.Errorf("the fourth step read %s on the reconnecting connection, want its pinned connection", subject)
				}
			}
			waitedAtMostTwice(t, a, "the pass across the reused revision", before)
			if msg := collectionPresent(t, r, key); msg.Sequence != old.Sequence {
				t.Errorf("the young text is at %d, want the reused revision %d", msg.Sequence, old.Sequence)
			}
		})
	}
}

// A writer hold with a restore of the bucket before a pass's fallback sync (case 25k, the run before
// the fallback sync): the pass holds its put on h.sync at BucketWriting, the restore ends one revision
// below a registered head and marks it lost, and the hold ends with the pinned connection gone. The
// put answers bus.ErrConnectionEnded or bus.ErrUnacknowledged, is never sent on the reconnecting
// connection, and the pass goes on to its end.
func TestAWriterHoldBeforeTheFallbackSyncEndsItWithItsPinnedConnection(t *testing.T) {
	hold := newBucketHold()
	r, a, c, logs, _ := collectionHoldRig(t, catchup.Hooks{BucketWriting: hold.writing})
	t.Cleanup(hold.end)
	pauseHeadSource(t, r, 1)
	abandonedCreation(t, r, 1)
	hold.arm(native.ContextSyncKeySubject)
	storeStart, pinnedStart := len(a.subjects(t)), len(a.pinnedSubjects(t))
	done := make(chan error, 1)
	go func() { done <- passCollector(a).Pass(testnats.Context(t)) }()
	testwait.Receive(t, "the fallback sync's put", hold.reached)
	lost := r.writer.Head(c.sid, c.ctx)
	logged := len(logs.Records())
	writerHold(t, r, c, listenerwire.CatchupLostKept)
	awaitServing(t, r, a)
	hold.end()
	if err := testwait.Receive(t, "the pass's end", done); err != nil {
		t.Fatal(err)
	}
	if !heldWriteEnded(logs.Records()[logged:]) {
		t.Errorf("the replica logged no fallback sync that ended with %v or %v", bus.ErrConnectionEnded, bus.ErrUnacknowledged)
	}
	if n := countOf(a.subjects(t)[storeStart:], native.ContextSyncKeySubject); n != 0 {
		t.Errorf("the replica published %s %d times on its reconnecting connection, want none", native.ContextSyncKeySubject, n)
	}
	if n := countOf(a.pinnedSubjects(t)[pinnedStart:], native.ContextSyncKeySubject); n > 1 {
		t.Errorf("the replica published %s %d times on its pinned connection, want the held put at most once", native.ContextSyncKeySubject, n)
	}
	keptLossMark(t, r, c, lost.Revision, "the pass across the writer hold")
}

// Every write of a collection pass goes on the replica's pinned connection, and none on its
// reconnecting one: the generation key, a confirmation and a witness record of the second step, the
// fallback sync, a needed text stored again, collection records, and the deletion markers of keys
// and heads.
func TestEveryWriteOfACollectionPassGoesOnThePinnedConnection(t *testing.T) {
	t.Run("the writes of a pass", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		clock := &collectionClock{}
		a := r.start("a", 0, replicaConfig{now: clock.now})
		retired := r.contextOf(1, rigSession, 0)
		retired.registered(alphaTopic)
		retired.retired()
		kept := r.contextOf(1, rigSession, 1)
		kept.registered(betaTopic)
		unconfirmed := r.contextOf(1, rigSession, 2)
		unconfirmedRegistration(t, r, unconfirmed)
		for _, c := range []*contextClient{retired, kept, unconfirmed} {
			landedHead(t, r, c)
		}
		clock.advance(73 * time.Hour)
		collector := passCollector(a)
		storeStart, pinnedStart := len(a.subjects(t)), len(a.pinnedSubjects(t))
		collectionPass(t, collector)
		if h := r.writer.Head(unconfirmed.sid, unconfirmed.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair == nil {
			t.Fatalf("the pass left the unconfirmed registration's head %+v, want its confirmation", h)
		}
		cid, orphan := abandonedCreation(t, r, 3)
		r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
		dropContextRecords(t, r)
		collectionPass(t, collector)
		headMarked(t, r, retired.ctx)
		headMarked(t, r, cid)
		generation, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
		if err != nil {
			t.Fatal(err)
		}
		authority, err := native.ContextAuthorityKeySubject(retired.sid, retired.ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		bucket := "$KV." + native.ContextRecordsBucket + "."
		pinned := a.pinnedSubjects(t)[pinnedStart:]
		for what, subject := range map[string]string{
			"the generation key":                     bucket + generation,
			"the confirmation":                       catchuptest.HeadKey(t, unconfirmed.sid, unconfirmed.ctx),
			"the fallback sync":                      native.ContextSyncKeySubject,
			"the needed text stored again":           bucket + collectionTopic(t, kept.ctx, betaTopic),
			"the retirement's collection record":     catchuptest.HeadKey(t, retired.sid, retired.ctx),
			"the authority part's deletion marker":   authority,
			"the abandoned text's deletion marker":   bucket + orphan,
			"the abandoned head's record and marker": catchuptest.HeadKey(t, rigSession, cid),
		} {
			if countOf(pinned, subject) == 0 {
				t.Errorf("%s, %s, was not published on the pinned connection", what, subject)
			}
		}
		for _, subject := range a.subjects(t)[storeStart:] {
			if strings.HasPrefix(subject, bucket) {
				t.Errorf("the pass published %s on the reconnecting connection", subject)
			}
		}
	})
	t.Run("the witness record", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		state := testWrittenResolution(t, r, "24d")
		c := state.c
		before := r.writer.Head(c.sid, c.ctx)
		a := r.start("a", 0, replicaConfig{now: func() time.Time { return time.Now().Add(49 * time.Hour) }})
		storeStart, pinnedStart := len(a.subjects(t)), len(a.pinnedSubjects(t))
		collectionPass(t, passCollector(a))
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value == nil || h.Value.Registration.Witness == nil || h.Value.Registration.Witness.Seq != 40 || h.Revision == before.Revision {
			t.Fatalf("the pass left the head %+v, want the witness record of new40 over %d", h, before.Revision)
		}
		headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
		if countOf(a.pinnedSubjects(t)[pinnedStart:], headKey) == 0 {
			t.Errorf("the witness record was not published on the pinned connection")
		}
		if n := countOf(a.subjects(t)[storeStart:], headKey); n != 0 {
			t.Errorf("the pass published %s %d times on the reconnecting connection", headKey, n)
		}
	})
}

// fallbackRound is one round of two replicas' passes started together, each replica's put on h.sync
// withheld at its pinned proxy until both are held or every pass that holds none has ended, and
// answers how many times each published h.sync there.
func fallbackRound(t *testing.T, replicas []*replica, collectors []*catchup.CollectorForTest) []int {
	t.Helper()
	starts := make([]int, len(replicas))
	held := make([]*testnats.Withheld, len(replicas))
	done := make([]chan error, len(replicas))
	for n, a := range replicas {
		starts[n] = len(a.pinnedSubjects(t))
		held[n] = a.pinned.Withhold(native.ContextSyncKeySubject, "")
		done[n] = make(chan error, 1)
	}
	for n := range replicas {
		go func() { done[n] <- collectors[n].Pass(testnats.Context(t)) }()
	}
	ended := make([]bool, len(replicas))
	for n := range replicas {
		select {
		case <-held[n].Held():
		case err := <-done[n]:
			if err != nil {
				t.Fatal(err)
			}
			ended[n] = true
		case <-testnats.Context(t).Done():
			t.Fatal("a pass neither put h.sync nor ended")
		}
	}
	for _, w := range held {
		w.Release()
	}
	puts := make([]int, len(replicas))
	for n, a := range replicas {
		if !ended[n] {
			if err := testwait.Receive(t, "the pass's end", done[n]); err != nil {
				t.Fatal(err)
			}
		}
		puts[n] = countOf(a.pinnedSubjects(t)[starts[n]:], native.ContextSyncKeySubject)
	}
	return puts
}

// Two replicas start their passes together every 10 minutes for 3 hours of the collection clock,
// with the source stopped (case 26o). The due contexts are creation heads that carry collect,
// written after the source stopped, so none is proved. Each round
// withholds each replica's put on h.sync until both are held, so both read the same h.sync revision.
// No other writer writes the bucket, so the rise of the bucket stream's last sequence over each hour
// counts the stored syncs, the first round's generation key aside: at most one, and every pass that
// finds a sync younger than an hour puts none. After the source resumes, the next passes prove and
// collect every due head.
func TestTwoReplicasStoreAtMostOneFallbackSyncInEachHour(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	env := []string{catchup.LandingWaitSetting + "=250ms"}
	hooks := catchup.Hooks{ClockSkew: new(time.Duration)}
	replicas := []*replica{r.start("a", 0, replicaConfig{now: clock.now, hooks: hooks, env: env}), r.start("b", 2, replicaConfig{now: clock.now, hooks: hooks, env: env})}
	collectors := []*catchup.CollectorForTest{passCollector(replicas[0]), passCollector(replicas[1])}
	pauseHeadSource(t, r, 1)
	defer resumeHeadSource(t, r, 1)
	var due []string
	for index := range 3 {
		cid := contextIDOf(t, rigSession, index)
		r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 1}}, 0)
		due = append(due, cid)
	}
	last := func() uint64 { return r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq }
	hourStart, generationKey := last(), uint64(1)
	for round := range 18 {
		sync, synced := collectionKey(t, r, native.ContextSyncKey)
		younger := synced && clock.now().Sub(sync.Time) < time.Hour
		waits := []int64{collectorWaits(t, replicas[0]), collectorWaits(t, replicas[1])}
		puts := fallbackRound(t, replicas, collectors)
		if younger && puts[0]+puts[1] != 0 {
			t.Errorf("round %d: the passes that found h.sync %s old put %v syncs, want none", round, clock.now().Sub(sync.Time), puts)
		}
		for n, a := range replicas {
			got := collectorWaits(t, a) - waits[n]
			waitedAtMostTwice(t, a, fmt.Sprintf("round %d: replica %s's pass", round, a.name), waits[n])
			if younger && got != 1 {
				t.Errorf("round %d: replica %s's pass that found h.sync %s old counted %d landing waits under collector, want its one wait for that sync", round, a.name, clock.now().Sub(sync.Time), got)
			}
		}
		// The rig's server stamps each sync with the wall clock, so the collection clock, which every
		// replica reads, runs from the stamp of the sync the bucket stored last.
		if after, stored := collectionKey(t, r, native.ContextSyncKey); stored && (!synced || after.Sequence != sync.Sequence) {
			clock.offset.Store(0)
		}
		if round%6 == 5 {
			if rise := last() - hourStart - generationKey; rise > 1 {
				t.Errorf("hour %d stored %d fallback syncs, want at most one", round/6, rise)
			}
			hourStart, generationKey = last(), 0
		}
		clock.advance(10 * time.Minute)
	}
	resumeHeadSource(t, r, 1)
	for n, collector := range collectors {
		before := collectorWaits(t, replicas[n])
		collectionPass(t, collector)
		waitedAtMostTwice(t, replicas[n], "the pass after the source resumed", before)
	}
	for _, cid := range due {
		headMarked(t, r, cid)
	}
}

// A pass creates the key g.<generation> of the bucket's current generation once, with an empty
// body, by a create at revision 0 with no Nats-Msg-Id; a pass of one context creates none; and
// later passes, with the clock past 72 hours, neither store it again nor delete it.
func TestAPassCreatesTheCurrentGenerationsKeyOnceAndNeverWritesOrCollectsIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	key, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
	if err != nil {
		t.Fatal(err)
	}
	collector := passCollector(a)
	collectionAttempt(t, collector, c.ctx)
	if msg, held := collectionKey(t, r, key); held {
		t.Fatalf("a pass of one context stored the generation key: %+v", msg)
	}
	collectionPass(t, collector)
	created := collectionPresent(t, r, key)
	if len(created.Data) != 0 || headerValueOf(created.Header, "Nats-Expected-Last-Subject-Sequence") != "0" {
		t.Errorf("the generation key holds %q with headers %v, want an empty body created at revision 0", created.Data, created.Header)
	}
	if ids := created.Header["Nats-Msg-Id"]; len(ids) != 0 {
		t.Errorf("the generation key carries the Nats-Msg-Id %v", ids)
	}
	for range 2 {
		clock.advance(73 * time.Hour)
		collectionPass(t, collector)
		if msg := collectionPresent(t, r, key); msg.Sequence != created.Sequence {
			t.Errorf("a later pass left the generation key at %d, want its creation at %d", msg.Sequence, created.Sequence)
		}
	}
}

// A collection record the collector writes on a lost head does not count as landed through the
// earlier epoch's record of that head subject (case 24j, the collector's half). After a restore of
// the bucket writes a loss mark on the head of a registration no reader has confirmed and pauses the
// new epoch's source (restoredHeadHistory), a pass proves nothing and deletes nothing: the loss mark
// lies above the bucket's restored_through, and no current-epoch record lands it. Once the source
// resumes, the next pass proves the loss mark by its fallback sync's record, deletes the old text it
// chose, and writes a collection record that keeps lost and confirms nothing, the source paused again
// just before that write. The pass after it deletes nothing after that record, until the new epoch's
// record of its revision lands once the source resumes.
func TestACollectionRecordOnALostHeadDoesNotLandUntilTheNewEpochsRecord(t *testing.T) {
	r, c := restoredHeadHistory(t, true)
	clock := &collectionClock{}
	config := unlandedReplicaConfig()
	config.now = clock.now
	headSubject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var pauseRecord atomic.Bool
	config.hooks.BucketWriting = func(_ context.Context, subject string) {
		if subject == headSubject && pauseRecord.CompareAndSwap(true, false) {
			pauseHeadSource(t, r, 2)
		}
	}
	a := r.start("a", 2, config)
	first := orphanText(t, r, c.ctx, "notifications.test.collect.lost.first")
	clock.advance(73 * time.Hour)
	collector := passCollector(a)
	lost := r.writer.Head(c.sid, c.ctx)
	collectionPass(t, collector)
	collectionPresent(t, r, first)
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != lost.Revision {
		t.Fatalf("the pass with the new epoch's source paused moved the lost head from %d to %+v, want nothing proved above restored_through", lost.Revision, h)
	}
	resumeHeadSource(t, r, 2)
	pauseRecord.Store(true)
	collectionPass(t, collector)
	collectionDeleted(t, r, first, "72h")
	recorded := r.writer.Head(c.sid, c.ctx)
	if v := recorded.Value; v == nil || v.Collect == nil || v.Lost != listenerwire.CatchupLostKept || v.Registration.ContextRetirementPair != nil || v.Registration.Witness != nil {
		t.Fatalf("the pass left the lost head %+v, want its collection record keeping lost, with no confirmation or witness", recorded)
	}
	second := orphanText(t, r, c.ctx, "notifications.test.collect.lost.second")
	tail := r.streamInfo(bus.Stream).State.LastSeq
	collectionPass(t, collector)
	collectionPresent(t, r, second)
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != recorded.Revision {
		t.Errorf("the pass before the new epoch's record landed moved the head from %d to %+v", recorded.Revision, h)
	}
	resumeHeadSource(t, r, 2)
	testwait.Until(t, "the new epoch's record of the collection record", func() (uint64, bool) {
		for _, record := range recordsAfter(r, c, tail) {
			if record.Revision == recorded.Revision {
				return record.Seq, true
			}
		}
		return 0, false
	})
	collectionPass(t, collector)
	collectionDeleted(t, r, second, "72h")
}

// A retired context's keys are not stored again under its retirement (case 26e): a pass past the
// refresh age stores the followed text again before the retirement; then the texts and the
// authority part keep their revisions through the passes 49, 60 and 71 hours after the retirement,
// and the whole context goes in the first pass after retirement + 72 hours. The server stamps each
// stored time with the wall clock, so the collection clock's offset is how old the keys and the
// retirement are at each pass.
func TestARetiredContextsKeysAreNotStoredAgainAndGoAfterRetirementPlus72Hours(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.followed(betaTopic)
	followedText := collectionTopic(t, c.ctx, betaTopic)
	first := collectionPresent(t, r, followedText)
	collector := passCollector(a)
	clock.offset.Store(int64(49 * time.Hour))
	before := collectorWaits(t, a)
	collectionPass(t, collector)
	waitedAtMostTwice(t, a, "the pass before the retirement", before)
	if again := collectionPresent(t, r, followedText); again.Sequence <= first.Sequence {
		t.Fatalf("the pass 49 hours after the follow left its text at %d, want it stored again", first.Sequence)
	}
	c.retired()
	landedHead(t, r, c)
	authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{collectionTopic(t, c.ctx, alphaTopic), followedText, authority}
	stored := map[string]uint64{}
	for _, key := range keys {
		stored[key] = collectionPresent(t, r, key).Sequence
	}
	for _, hours := range []time.Duration{49, 60, 71} {
		clock.offset.Store(int64(hours * time.Hour))
		before := collectorWaits(t, a)
		collectionPass(t, collector)
		waitedAtMostTwice(t, a, fmt.Sprintf("the pass %d hours after the retirement", hours), before)
		for _, key := range keys {
			if msg := collectionPresent(t, r, key); msg.Sequence != stored[key] {
				t.Errorf("the pass %d hours after the retirement stored %s again at %d, over %d", hours, key, msg.Sequence, stored[key])
			}
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired {
			t.Fatalf("the pass %d hours after the retirement left the head %+v, want the retirement", hours, h)
		}
	}
	clock.offset.Store(int64(73 * time.Hour))
	before = collectorWaits(t, a)
	collectionPass(t, collector)
	waitedAtMostTwice(t, a, "the pass 73 hours after the retirement", before)
	for _, key := range keys {
		collectionDeleted(t, r, key, "72h")
	}
	headMarked(t, r, c.ctx)
}

// scaledHour is an hour of the tests that date a retired head on the wall clock: the server stamps
// every stored time a dating reads, and the collection clock moves all of them alike, so only the
// wall clock sets a registration, a retirement, a part and a restore hours apart. It is longer than
// the 250 ms that the server's age check may lag a message's expiry, and 72 of them are a whole
// number of seconds, the unit of a marker's Nats-TTL.
const scaledHour = 375 * time.Millisecond

// scaledCollection is two replicas' collections at R7's ages in scaled hours, their markers expiring
// after 72 of them, on one passClock that holds both services' time at each pass's start; each,
// where set, runs before each pass.
type scaledCollection struct {
	t          *testing.T
	replicas   []*replica
	clock      *passClock
	collectors []*catchup.CollectorForTest
	each       func()
}

// startScaledCollection starts the replicas name, at member, and name+"-second", at the next member.
func startScaledCollection(t *testing.T, r *rig, name string, member int) *scaledCollection {
	t.Helper()
	s := &scaledCollection{t: t, clock: &passClock{}}
	ages := catchup.CollectionAgesForTest{Refresh: 48 * scaledHour, Delete: 72 * scaledHour, MarkerTTL: (72 * scaledHour).String()}
	for i, called := range []string{name, name + "-second"} {
		config := recoveryReplicaConfig()
		config.now = s.clock.now
		a := r.start(called, (member+i)%len(r.cluster.Servers), config)
		s.replicas = append(s.replicas, a)
		s.collectors = append(s.collectors, catchup.NewCollectorForTest(a.service, ages))
	}
	return s
}

// pass runs each, then a collection pass of each replica in turn, both services' time held at the
// first one's start, each of which waits at most twice, and answers that time.
func (s *scaledCollection) pass() time.Time {
	s.t.Helper()
	if s.each != nil {
		s.each()
	}
	at := s.clock.hold()
	defer s.clock.release()
	for i, a := range s.replicas {
		before := collectorWaits(s.t, a)
		collectionPass(s.t, s.collectors[i])
		waitedAtMostTwice(s.t, a, "replica "+a.name+"'s pass at "+at.Format(time.StampMilli), before)
	}
	return at
}

// stop stops both replicas.
func (s *scaledCollection) stop() {
	s.t.Helper()
	for _, a := range s.replicas {
		stopReplica(s.t, a)
	}
}

// scaledAt waits until the wall clock reaches hours scaled hours after from.
func scaledAt(t *testing.T, from time.Time, hours float64) {
	t.Helper()
	target := from.Add(time.Duration(hours * float64(scaledHour)))
	testwait.Until(t, fmt.Sprintf("%v scaled hours after %s", hours, from.Format(time.StampMilli)), func() (bool, bool) {
		due := !time.Now().Before(target)
		return due, due
	})
}

// scaledSince is how many scaled hours at is after from.
func scaledSince(from, at time.Time) float64 {
	return float64(at.Sub(from)) / float64(scaledHour)
}

// headGoesWithin runs a pass at each scaled hour from + first, from + first + 1 and on, and fails t
// unless c's head key holds a value after each pass that started stays scaled hours after from or
// earlier, and holds a deletion marker after the passes that started by from + by: a head still held
// after a pass that started later fails, and so does one deleted in such a pass once a pass after
// stays kept it. A by of stays asks the head to go in the first pass after stays.
func (s *scaledCollection) headGoesWithin(r *rig, c *contextClient, from time.Time, first, stays, by float64) {
	s.t.Helper()
	keptPastStays := false
	for hours := first; ; hours++ {
		scaledAt(s.t, from, hours)
		at := scaledSince(from, s.pass())
		h := r.writer.Head(c.sid, c.ctx)
		switch {
		case h.Marker && at <= stays:
			s.t.Fatalf("the pass %.2f scaled hours on deleted the head, which stays until %v", at, stays)
		case h.Marker && at > by && keptPastStays:
			s.t.Fatalf("the pass %.2f scaled hours on deleted the head of %s, past %v, after a pass past %v kept it", at, c.ctx, by, stays)
		case h.Marker:
			return
		case h.Value == nil:
			s.t.Fatalf("the pass %.2f scaled hours on left the head neither held nor marked: %+v", at, h)
		case at > by:
			s.t.Fatalf("the head of %s was still held %.2f scaled hours on, past %v: %+v", c.ctx, at, by, h)
		}
		keptPastStays = at > stays
	}
}

// recordStoredAt is the stored time of ENVOY_NOTIFICATIONS's record of the revision c's head key
// holds now, once it has landed.
func recordStoredAt(t *testing.T, r *rig, c *contextClient) time.Time {
	t.Helper()
	seq := r.writer.Landed(c.sid, c.ctx, r.writer.Head(c.sid, c.ctx).Revision)
	msg, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, seq)
	if err != nil {
		t.Fatal(err)
	}
	return msg.Time
}

// stagedPart stores, by a part request of a registration attempt of c that never sends its
// manifest, one staged authority part under c's head, and answers the part's stored time.
func stagedPart(t *testing.T, r *rig, c *contextClient) time.Time {
	t.Helper()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}}})
	key, err := native.ContextStagedKey(c.sid, c.ctx, change, 0)
	if err != nil {
		t.Fatal(err)
	}
	return collectionPresent(t, r, key).Time
}

// notificationsArchive is a snapshot of ENVOY_NOTIFICATIONS now, taken with its sources off.
func notificationsArchive(t *testing.T, r *rig) testnats.StreamSnapshot {
	t.Helper()
	config := r.streamInfo(bus.Stream).Config
	without := config
	without.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), without); err != nil {
		t.Fatal(err)
	}
	archive, err := testnats.SnapshotStream(testnats.Context(t), r.operator, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	return archive
}

// restoreNotificationsFrom restores ENVOY_NOTIFICATIONS from archive, which loses every message stored
// after it: the stream made again with its catchup-retirements durable, a recovery record that names
// the restore and gives the stream a new identity, and the next epoch's source of the bucket from
// revision from, so the bucket's head written at from lands again. The test stops every replica first.
func restoreNotificationsFrom(t *testing.T, r *rig, archive testnats.StreamSnapshot, from uint64) {
	t.Helper()
	ctx := testnats.Context(t)
	previous := r.writer.NotificationsIdentity()
	epoch := nextHeadEpoch(t, r.streamInfo(bus.Stream).Config.Sources)
	for attempt := 1; ; attempt++ {
		if err := r.js.DeleteStream(ctx, bus.Stream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Fatal(err)
		}
		r.cluster.AwaitMetaApplied(t)
		err := testnats.RestoreStream(ctx, r.operator, bus.Stream, archive)
		if err == nil {
			break
		}
		if attempt == 5 {
			t.Fatalf("restore %s, attempt %d: %v", bus.Stream, attempt, err)
		}
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, bus.Stream)
	admin, err := r.operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	retirements := topology.CatchupRetirementsFixedSettings().Config
	if _, err := admin.AddConsumer(bus.Stream, &retirements, natsgo.Context(ctx)); err != nil {
		t.Fatalf("make the restored stream's durable %s: %v", retirements.Durable, err)
	}
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: fmt.Sprintf("test-written-notifications-restore-%d", epoch), PreviousStreamID: previous,
		StreamID: fmt.Sprintf("notifications-restored-%d", epoch), RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	catchuptest.AttachHeadSource(t, r.cluster, epoch, from)
}

// registeredAfterAnArchive archives ENVOY_NOTIFICATIONS, stores 12 notifications after the archive,
// and registers c, so the registration's records lie above what the archive holds.
func registeredAfterAnArchive(t *testing.T, r *rig, c *contextClient) testnats.StreamSnapshot {
	t.Helper()
	archive := notificationsArchive(t, r)
	for range 12 {
		r.writer.Notification("notifications.github.acme.collect.after.archive", []byte("stored after the archive"))
	}
	c.registered(alphaTopic)
	landedHead(t, r, c)
	return archive
}

// stopReplica stops a's service, so no replica runs while the test restores ENVOY_NOTIFICATIONS.
func stopReplica(t *testing.T, a *replica) {
	t.Helper()
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

// A registration after an archive of ENVOY_NOTIFICATIONS, a restore of the stream from that archive
// 50 hours later, then a retirement (case 26f), on scaled hours: the server stamps these times, and
// the collection clock cannot move them apart. The restore loses the registration's records, so the
// retirement's record lands below the registration's own sequence. The pass searches for it from the
// registration's pair mapped through the recovery chain, finds it and dates the retirement by it: the
// tail check answers retired, and the pass keeps the head and the context's text, though the text is
// more than 72 hours old, until 72 hours after the retirement.
func TestARetirementAfterANotificationsRestoreIsNotCollectedEarly(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	archive := registeredAfterAnArchive(t, r, c)
	text := collectionTopic(t, c.ctx, alphaTopic)
	registeredAt := collectionPresent(t, r, text).Time
	scaledAt(t, registeredAt, 50)
	stopReplica(t, a)
	restoreNotificationsFrom(t, r, archive, r.writer.Head(c.sid, c.ctx).Revision)
	s := startScaledCollection(t, r, "b", 2)
	retirement := c.retired()
	retiredAt := recordStoredAt(t, r, c)
	// retiredTail binds a history with no restore, so the step checks the challenge's parts itself.
	what := "the tail check of the retired context"
	challenge := tailChallenge(t, what, native.ContextChallengeRetired, c.tailCheck())
	bindsHead(t, r, c, what, challenge)
	if want := (native.ContextRetirementPair{Seq: retirement, Stream: r.writer.RegistrationStream()}); challenge.Challenge.Retirement == nil || *challenge.Challenge.Retirement != want {
		t.Errorf("%s names the retirement %+v, want %+v", what, challenge.Challenge.Retirement, want)
	}
	scaledAt(t, registeredAt, 73.5)
	s.pass()
	collectionPresent(t, r, text)
	s.headGoesWithin(r, c, retiredAt, 69.5, 72, 74)
}

// A restore of ENVOY_NOTIFICATIONS 30 hours into a retirement (case 26h), on scaled hours: the server
// stamps these times, and the collection clock cannot move them apart. The restore, from an archive
// taken before the registration, loses the registration's and the retirement's records, and the
// bucket's next epoch lands the retirement's head again, below the registration's own sequence. The
// head stays until 72 hours after that record, though the retirement is more than 72 hours old
// earlier, and goes in the first pass after that.
func TestARetiredHeadStaysUntil72HoursAfterANotificationsRestoreInItsLife(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	archive := registeredAfterAnArchive(t, r, c)
	c.retired()
	scaledAt(t, recordStoredAt(t, r, c), 30)
	stopReplica(t, a)
	restoreNotificationsFrom(t, r, archive, r.writer.Head(c.sid, c.ctx).Revision)
	relandedAt := recordStoredAt(t, r, c)
	s := startScaledCollection(t, r, "b", 2)
	s.headGoesWithin(r, c, relandedAt, 72-30+0.5, 72, 72)
}

// A part of a registration attempt that never sends its manifest, stored under a retired head 71
// hours after the retirement (case 26j), on scaled hours: the server stamps these times, and the
// collection clock cannot move them apart. The head stays while the part is 72 hours old or younger,
// and goes within 74 hours of the part's write.
func TestAPartStoredUnderARetiredHeadKeepsTheHeadUntilItIsOlderThan72Hours(t *testing.T) {
	r := newRig(t, rigConfig{})
	s := startScaledCollection(t, r, "a", 0)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	scaledAt(t, recordStoredAt(t, r, c), 71)
	partAt := stagedPart(t, r, c)
	s.headGoesWithin(r, c, partAt, 0.5, 72, 74)
}

// A restore of ENVOY_NOTIFICATIONS 30 hours into a retirement, and a part stored under the retired
// head 71 hours after the retirement (case 26l), on scaled hours: the server stamps these times, and
// the collection clock cannot move them apart. The head stays until the part is more than 72 hours
// old, and goes within 74 hours of the part's write.
func TestARestoreAndALatePartUnderARetiredHeadKeepTheHeadUntilThePartIsOlderThan72Hours(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	archive := registeredAfterAnArchive(t, r, c)
	c.retired()
	retiredAt := recordStoredAt(t, r, c)
	scaledAt(t, retiredAt, 30)
	stopReplica(t, a)
	restoreNotificationsFrom(t, r, archive, r.writer.Head(c.sid, c.ctx).Revision)
	s := startScaledCollection(t, r, "b", 2)
	scaledAt(t, retiredAt, 71)
	partAt := stagedPart(t, r, c)
	s.headGoesWithin(r, c, partAt, 0.5, 72, 74)
}

// syncNow puts a nonce to h.sync as a test writer, so the source's record of it proves every head
// written before it.
func syncNow(t *testing.T, r *rig) {
	t.Helper()
	revision := uint64(0)
	if msg, held := collectionKey(t, r, native.ContextSyncKey); held {
		revision = msg.Sequence
	}
	r.writer.WriteKey(native.ContextSyncKey, encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()}), revision)
}

// ENVOY_NOTIFICATIONS, keeping records 72 scaled hours, is restored once 10 hours before a
// retirement; parts of a registration attempt that never sends its manifest are stored under the
// retired head 24 and 71 hours after it; and the stream is restored again 100 hours after it, from an
// archive taken after the retirement's own record expired (case 26n). It runs on scaled hours: the
// server stamps these times, and the collection clock cannot move them apart. A test writer's sync
// before each pass keeps the heads provable once their records leave by age. The head stays until the
// second restore's first sourced record, the head that the next epoch lands again, has left by age,
// about 72 hours after the restore, and goes within 74 hours of the restore.
func TestARetiredHeadWaitsForTheLatestRestoresFirstSourcedRecordToLeave(t *testing.T) {
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Stream != nil && store.Stream.Name == bus.Stream {
			store.Stream.MaxAge, store.Stream.Duplicates = 72*scaledHour, scaledHour
		}
	}})
	if got := r.streamInfo(bus.Stream).Config.MaxAge; got != 72*scaledHour {
		t.Fatalf("%s keeps its records %s, want 72 scaled hours, %s", bus.Stream, got, 72*scaledHour)
	}
	a := startScaledCollection(t, r, "a", 0)
	a.each = func() { syncNow(t, r) }
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	landedHead(t, r, c)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-notifications-restore-once", PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID: "notifications-restored-once", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	scaledAt(t, time.Now(), 10)
	c.retired()
	retiredAt := recordStoredAt(t, r, c)
	var archive *testnats.StreamSnapshot
	parts := 0
	for hours := 0.5; hours < 100; hours++ {
		scaledAt(t, retiredAt, hours)
		switch {
		case parts == 0 && hours > 24, parts == 1 && hours > 71:
			stagedPart(t, r, c)
			parts++
		case archive == nil && hours > 80:
			snapshot := notificationsArchive(t, r)
			archive = &snapshot
		}
		a.pass()
		if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Value == nil {
			t.Fatalf("the pass %v scaled hours after the retirement deleted the head before the second restore", hours)
		}
	}
	a.stop()
	restoreNotificationsFrom(t, r, *archive, r.writer.Head(c.sid, c.ctx).Revision)
	relandedAt := recordStoredAt(t, r, c)
	b := startScaledCollection(t, r, "b", 2)
	b.each = a.each
	b.headGoesWithin(r, c, relandedAt, 0.5, 72, 74)
}

// passTimer is a timer that a replica's collection run asked for through Hooks.PassTimer: its
// duration, whether the test held a pass when run asked for it, and the channel the test fires it
// on. run waits in the hook until the test closes resume.
type passTimer struct {
	d         time.Duration
	meanwhile bool
	fire      chan time.Time
	resume    chan struct{}
}

// passTimers hands the test each timer the collection's run asks for, in order; held marks those
// run asks for while the test holds a pass.
type passTimers struct {
	asked chan passTimer
	held  atomic.Bool
}

func newPassTimers() *passTimers { return &passTimers{asked: make(chan passTimer)} }

// hook is a replica's Hooks.PassTimer.
func (p *passTimers) hook(ctx context.Context, d time.Duration) <-chan time.Time {
	timer := passTimer{d: d, meanwhile: p.held.Load(), fire: make(chan time.Time, 1), resume: make(chan struct{})}
	select {
	case p.asked <- timer:
	case <-ctx.Done():
		return timer.fire
	}
	select {
	case <-timer.resume:
	case <-ctx.Done():
	}
	return timer.fire
}

// next is the next timer run asks for, with run held in the hook until the test closes its resume.
func (p *passTimers) next(t *testing.T, what string) passTimer {
	t.Helper()
	return testwait.Receive(t, what, p.asked)
}

// take is the next timer run asks for, with run let go on at once.
func (p *passTimers) take(t *testing.T, what string) passTimer {
	t.Helper()
	timer := p.next(t, what)
	close(timer.resume)
	return timer
}

// A pass past its hour (case 26i). A creation record written 72 hours before is met by a pass that
// starts just before it turns due, then by the next pass, which the test holds at its write of the
// head's collection record for its whole hour, and the head goes within 74 hours of its write. The
// test then holds a third pass at its scan's first read on the replica's proxy, a creation record
// that carries collect written for it to delete, and fires its hour mark: the series reads 1 and is
// served as a counter. With the clock moved three more hours and every timer that run asks for
// meanwhile fired, it still reads 1. Released, the pass goes on to its end, deleting that head, and
// the next pass starts with no wait.
func TestAPassPastItsHourIsCountedOnceGoesOnToItsEndAndTheNextStartsWhenItEnds(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	timers := newPassTimers()
	first := contextIDOf(t, rigSession, 0)
	firstKey, err := native.ContextHeadKey(rigSession, first)
	if err != nil {
		t.Fatal(err)
	}
	var holding atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	writing := func(ctx context.Context, subject string) {
		if subject != "$KV."+native.ContextRecordsBucket+"."+firstKey || !holding.CompareAndSwap(true, false) {
			return
		}
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{PassTimer: timers.hook, BucketWriting: writing}})
	r.writer.Landed(rigSession, first, r.writer.WriteHead(rigSession, first, listenerwire.CatchupContextCreation{Create: true}, 0))
	written := collectionPresent(t, r, firstKey).Time
	clock.advance(72*time.Hour - time.Minute)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).Run(ctx) }()

	waits := collectorWaits(t, a)
	timers.take(t, "the first pass's hour mark")
	wait := timers.take(t, "the wait after the first pass")
	waitedAtMostTwice(t, a, "the first pass", waits)
	waits = collectorWaits(t, a)
	if wait.d <= 0 || wait.d >= time.Hour {
		t.Fatalf("after the first pass run waits %s, want less than the hour", wait.d)
	}
	if h := r.writer.Head(rigSession, first); h.Marker {
		t.Fatalf("the pass before the creation record turned due deleted it: %+v", h)
	}
	clock.advance(time.Hour)
	holding.Store(true)
	wait.fire <- time.Now()
	timers.take(t, "the second pass's hour mark")
	testwait.Receive(t, "the second pass's write of the head's collection record", entered)
	clock.advance(time.Hour)
	close(release)

	third := timers.next(t, "the third pass's hour mark, with no wait")
	waitedAtMostTwice(t, a, "the second pass", waits)
	waits = collectorWaits(t, a)
	if third.d != time.Hour {
		t.Fatalf("after the second pass run asked for a timer of %s, want the third pass's hour mark", third.d)
	}
	if h := r.writer.Head(rigSession, first); !h.Marker {
		t.Fatalf("the second pass left the creation record written 72 hours before: %+v", h)
	}
	if age := clock.now().Sub(written); age > 74*time.Hour {
		t.Fatalf("the creation record went %s after its write, past 74 hours", age)
	}
	if n := scrape(t, a.service).values[catchup.CollectionPassesUnfinishedSeries]; n != 0 {
		t.Fatalf("the series reads %d after two passes that ended before their hour marks, want 0", n)
	}
	second := contextIDOf(t, rigSession, 1)
	r.writer.Landed(rigSession, second, r.writer.WriteHead(rigSession, second, listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{}}, 0))
	read := a.proxy.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, "")
	defer read.Release()
	timers.held.Store(true)
	close(third.resume)
	testwait.Receive(t, "the third pass's first read of the bucket", read.Held())
	third.fire <- time.Now()
	// The hour mark counts the pass at once; a few seconds bound a loaded machine's delay.
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		return scrape(t, a.service).values[catchup.CollectionPassesUnfinishedSeries] == 1
	}) {
		t.Fatalf("the series reads %d after the third pass's hour mark fired, want the pass counted once", scrape(t, a.service).values[catchup.CollectionPassesUnfinishedSeries])
	}
	if kind := scrape(t, a.service).types[catchup.CollectionPassesUnfinishedSeries]; kind != "counter" {
		t.Errorf("%s is served as %q, want a counter", catchup.CollectionPassesUnfinishedSeries, kind)
	}
	clock.advance(3 * time.Hour)
	timers.held.Store(false)
	read.Release()

	meanwhile := 0
	next := timers.next(t, "the next timer after the third pass's release")
	for next.meanwhile {
		meanwhile++
		close(next.resume)
		next.fire <- time.Now()
		next = timers.next(t, "the next timer after one asked for while the third pass was held")
	}
	if meanwhile != 0 {
		t.Errorf("run asked for %d timers while the third pass was held, want none", meanwhile)
	}
	waitedAtMostTwice(t, a, "the third pass", waits)
	if n := scrape(t, a.service).values[catchup.CollectionPassesUnfinishedSeries]; n != 1 {
		t.Errorf("the series reads %d after the third pass, want 1", n)
	}
	if next.d != time.Hour {
		t.Errorf("after the third pass run asked for a timer of %s, want the next pass's hour mark at once", next.d)
	}
	if h := r.writer.Head(rigSession, second); !h.Marker {
		t.Errorf("the third pass did not go on to its end: the creation record that carries collect is %+v", h)
	}
	cancel()
	if err := testwait.Receive(t, "the collection run's end", done); err != nil {
		t.Fatal(err)
	}
}

// corruptRecordRegistration writes a registration of c, confirmed with its own record's pair as its
// birth pair and witness, then a corrupt value of its head key and the registration again, so its
// head subject holds a corrupt record: an input of (24h), whose resolution answers unavailable.
func corruptRecordRegistration(t *testing.T, r *rig, c *contextClient) {
	t.Helper()
	_, revision, seq := unconfirmedRegistration(t, r, c)
	h := *r.writer.Head(c.sid, c.ctx).Value
	stream := r.writer.RegistrationStream()
	h.Registration.Identity.Revision, h.Change.Identity.Revision = new(revision), new(revision)
	h.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: stream}
	h.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: h.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: stream}}
	revision = r.writer.WriteHead(c.sid, c.ctx, h, revision)
	confirmed := r.writer.Landed(c.sid, c.ctx, revision)
	key, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	revision = r.writer.WriteKey(key, []byte(`{"v":2,"status":"registered"}`), revision)
	newest := func(after uint64) func() (uint64, bool) {
		return func() (uint64, bool) {
			msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, c.contextSubject())
			return msg.Sequence, err == nil && msg.Sequence > after
		}
	}
	corrupt := testwait.Until(t, "the corrupt sourced record to arrive", newest(confirmed))
	r.writer.WriteHead(c.sid, c.ctx, h, revision)
	testwait.Until(t, "the valid head after the corrupt record to land", newest(corrupt))
}

// The third run of case (24d). No session reads the context after the restore, and the bucket holds
// keys of three contexts before the target's: one whose head key does not decode, so the second
// step's read of it answers unavailable; one whose head answers unavailable only to the fourth
// step (a corrupt record, an input of (24h)); and one whose confirmation is refused, by a write of
// its head that the test makes from BucketWriting, just before the replica's write. The target's
// head key turns 48 hours old just after the first pass starts, so that pass skips it. The next
// pass, an hour later, spends earlierPagesTake of the service's clock on the earlier pages, the
// test moving the clock at the refused write, then goes on past the three contexts and writes the
// target's witness, within two hours of its turning 48 hours old and before its hour mark, and the
// series stays 0: on the service's clock the witness write and the pass's end, where run asks for
// the wait before the next pass, each come after the earlier pages and within the hour of the
// pass's start. Then every record expires, new40 among them, and two fresh replicas start one after
// the other: the tail check and the registration's retry each resolve new40 from the witness on
// each, the first asking the tail check first and the second the retry, and neither commits.
func TestAPassWritesTheWitnessOfAHeadOnItsLastPagePastUnavailableAndRefusedKeys(t *testing.T) {
	// earlierPagesTake is under the hour, and leaves the witness within two hours of the target's
	// turning 48 hours old, which an hour of waiting between the passes already takes most of.
	const earlierPagesTake = 45 * time.Minute
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	timers := newPassTimers()
	unreadable, unavailable, refused := r.contextOf(1, rigSession, 3), r.contextOf(1, rigSession, 1), r.contextOf(1, rigSession, 2)
	refusedKey, err := native.ContextHeadKey(refused.sid, refused.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var refuse atomic.Bool
	refusal := make(chan error, 1)
	var witnessing atomic.Pointer[string]
	var witnessAt atomic.Pointer[time.Time]
	writing := func(ctx context.Context, subject string) {
		if target := witnessing.Load(); target != nil && subject == *target {
			at := clock.now()
			witnessAt.CompareAndSwap(nil, &at)
		}
		if subject != "$KV."+native.ContextRecordsBucket+"."+refusedKey || !refuse.CompareAndSwap(true, false) {
			return
		}
		clock.advance(earlierPagesTake)
		client := &bus.Client{Conn: r.operator}
		msg, err := client.LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
		if err == nil {
			_, err = client.UpdateKey(ctx, native.ContextRecordsBucket, refusedKey, msg.Data, msg.Sequence)
		}
		refusal <- err
	}
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{PassTimer: timers.hook, BucketWriting: writing}})
	before := time.Now()
	for _, c := range []*contextClient{unreadable, unavailable, refused} {
		const topic = "notifications.test.collect.earlier.page"
		r.writer.WriteKey(collectionTopic(t, c.ctx, topic), []byte(topic), 0)
	}
	state := testWrittenResolution(t, r, "24d")
	target := state.c
	registration := r.writer.Head(target.sid, target.ctx).Value.Registration
	targetKey, err := native.ContextHeadKey(target.sid, target.ctx)
	if err != nil {
		t.Fatal(err)
	}
	turns := collectionPresent(t, r, targetKey).Time.Add(48 * time.Hour)
	corruptRecordRegistration(t, r, unavailable)
	unconfirmedRegistration(t, r, refused)
	// Written after the registrations above, whose count of the session's heads reads every head key.
	unreadableKey, err := native.ContextHeadKey(unreadable.sid, unreadable.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.WriteKey(unreadableKey, []byte(`{"v":2,"status":"registered"}`), 0)
	refuse.Store(true)
	clock.advance(48*time.Hour - time.Since(before) - time.Minute)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).Run(ctx) }()

	timers.take(t, "the first pass's hour mark")
	if started := clock.now(); !started.Before(turns) {
		t.Fatalf("the first pass started %s after the target turned 48 hours old", started.Sub(turns))
	}
	wait := timers.take(t, "the wait after the first pass")
	if w := r.writer.Head(target.sid, target.ctx).Value.Registration.Witness; w == nil || w.Seq != 35 {
		t.Fatalf("the first pass, before the target turned 48 hours old, wrote its witness %+v", w)
	}
	clock.advance(time.Hour)
	targetSubject := "$KV." + native.ContextRecordsBucket + "." + targetKey
	witnessing.Store(&targetSubject)
	wait.fire <- time.Now()
	timers.take(t, "the second pass's hour mark")
	passStart := clock.now()
	after := timers.take(t, "the wait after the second pass")
	passEnd := clock.now()
	if at := witnessAt.Load(); at == nil || at.Sub(passStart) < earlierPagesTake || at.Sub(passStart) >= time.Hour {
		t.Fatalf("the second pass, started at %s, wrote the target's witness at %v, want after its earlier pages took %s and within its hour", passStart, at, earlierPagesTake)
	}
	if took := passEnd.Sub(passStart); took < earlierPagesTake || took >= time.Hour {
		t.Fatalf("the second pass, started at %s, ended at %s, %s later, want after its earlier pages took %s and within its hour", passStart, passEnd, took, earlierPagesTake)
	}
	if after.d >= time.Hour {
		t.Fatalf("the second pass asked for a timer of %s at its end, want the wait before the next pass, under its hour", after.d)
	}
	if w := r.writer.Head(target.sid, target.ctx).Value.Registration.Witness; w == nil || w.Seq != 40 || w.Stream != r.writer.RegistrationStream() {
		t.Fatalf("the second pass left the target's witness %+v, want new40", w)
	}
	if err := testwait.Receive(t, "the refused context's head written before the replica's write", refusal); err != nil {
		t.Fatal(err)
	}
	if late := clock.now().Sub(turns); late > 2*time.Hour {
		t.Errorf("the target's witness was written %s after it turned 48 hours old, past two hours", late)
	}
	if n := scrape(t, a.service).values[catchup.CollectionPassesUnfinishedSeries]; n != 0 {
		t.Errorf("the series reads %d after passes that ended before their hour marks, want 0", n)
	}
	cancel()
	if err := testwait.Receive(t, "the collection run's end", done); err != nil {
		t.Fatal(err)
	}
	// A tail check reads every head key of the session, so the head key made undecodable for the
	// passes goes before the readers restart.
	kv, err := r.js.KeyValue(testnats.Context(t), native.ContextRecordsBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Delete(testnats.Context(t), unreadableKey); err != nil {
		t.Fatal(err)
	}
	state.expireThrough = r.writer.Landed(target.sid, target.ctx, r.writer.Head(target.sid, target.ctx).Revision)
	state.expireRecords(t, r)
	new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
	tail := func(name string) {
		what := "the tail check of replica " + name + " after new40 expired"
		revision, last := headRevision(t, r, target), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		answer := target.tailCheck()
		// A tail check whose landing wait passes landing_wait answers unavailable, which a loaded
		// machine reaches; a library asks again.
		for range tailRetries {
			if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
				break
			}
			answer = target.tailCheck()
		}
		// The other contexts' heads are written after the target's records, so none is earlier, and
		// the first watermark is the target's captured triple.
		answersRegistration(t, what, registeredTail(t, what, answer).Registration, registration, new40, registration.Watermark.Seq, registration.Watermark.At)
		committedNothing(t, r, target, what, revision, last)
	}
	retry := func(name string) {
		what := "the registration's retry on replica " + name + " after new40 expired"
		revision, last := headRevision(t, r, target), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		answer := target.registerWith(retryOf(state.registration))
		// A registration whose landing wait passes landing_wait answers unavailable too, and a
		// library sends it again.
		for range unavailableRetries {
			if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
				break
			}
			answer = target.registerWith(retryOf(state.registration))
		}
		answersPair(t, what, admitted(t, what, answer), state.registration.Change, new40)
		committedNothing(t, r, target, what, revision, last)
	}
	reader := a
	for _, restart := range []struct {
		name        string
		first, then func(name string)
	}{{"b", tail, retry}, {"c", retry, tail}} {
		stopReplica(t, reader)
		reader = r.start(restart.name, 2, recoveryReplicaConfig())
		restart.first(restart.name)
		restart.then(restart.name)
	}
}

// A retry whose original commit lands while the retry runs takes effect once (case 3, third run):
// replica a's follow F is held at its head-key write until F's retry on replica b has looked for F
// in its step 2, found none and reached its commit. With the head source paused, the original write
// is released and stored, so the retry's commit is refused; its next step 2 reads the head F wrote
// and waits for F's record, which the test lets land at that wait. The retry then finds F and
// answers F's commit answer, and the head subject holds one record of F.
func TestARetryWhoseOriginalLandsDuringItTakesEffectOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	held := a.pinned.Withhold(catchuptest.HeadKey(t, c.sid, c.ctx), "")
	defer held.Release()
	ctx := testnats.Context(t)
	change := newChangeID()
	type changeResult struct {
		commit native.ContextCommitAnswer
		err    error
	}
	original := make(chan changeResult, 1)
	go func() {
		commit, err := catchup.CollectionFollowForTest(ctx, a.service, c.sid, c.ctx, change, []string{betaTopic})
		original <- changeResult{commit: commit, err: err}
	}()
	testwait.Receive(t, "the original commit's head write", held.Held())
	var committing, landing atomic.Bool
	atCommit, proceed, waiting := make(chan struct{}), make(chan struct{}), make(chan struct{})
	b := r.start("b", 1, replicaConfig{hooks: catchup.Hooks{
		RecordWriting: func(ctx context.Context, subject string) {
			if !committing.CompareAndSwap(true, false) {
				return
			}
			close(atCommit)
			select {
			case <-proceed:
			case <-ctx.Done():
			}
		},
		LandingReading: func(ctx context.Context, subject string, revision uint64) {
			if landing.CompareAndSwap(true, false) {
				close(waiting)
			}
		},
	}})
	committing.Store(true)
	retried := make(chan changeResult, 1)
	go func() {
		commit, err := catchup.CollectionFollowForTest(ctx, b.service, c.sid, c.ctx, change, []string{betaTopic})
		retried <- changeResult{commit: commit, err: err}
	}()
	select {
	case <-atCommit:
	case result := <-retried:
		t.Fatalf("the retry answered %+v, %v before its commit", result.commit, result.err)
	case <-ctx.Done():
		t.Fatal("the retry did not reach its commit")
	}
	pauseHeadSource(t, r, 1)
	defer resumeHeadSource(t, r, 1)
	held.Release()
	testwait.Until(t, "the original commit's head write to be stored", func() (uint64, bool) {
		h := r.writer.Head(c.sid, c.ctx)
		return h.Revision, h.Value != nil && h.Value.Change.ID == change
	})
	landing.Store(true)
	close(proceed)
	testwait.Receive(t, "the retry's wait for the record of the head the original wrote", waiting)
	resumeHeadSource(t, r, 1)
	first := testwait.Receive(t, "the original commit's answer", original)
	if first.err != nil {
		t.Fatal(first.err)
	}
	retry := testwait.Receive(t, "the retry's answer", retried)
	if retry.err != nil {
		t.Fatal(retry.err)
	}
	if retry.commit.Seq != first.commit.Seq || retry.commit.RegistrationSeq != first.commit.RegistrationSeq {
		t.Errorf("the retry answered %+v, want the original commit's answer %+v", retry.commit, first.commit)
	}
	records := 0
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.ID == change {
			records++
		}
	}
	if records != 1 {
		t.Errorf("the head subject holds %d records of %s, want the original commit's alone", records, change)
	}
}

// Catch-up stops after each store of step 1 of a follow of two topics, before its commit, and
// after a commit whose answer is lost (case 5): replica a's pinned proxy holds the write past the
// stop, the second text's store or the commit, or the stored commit's answer, and the connection is
// then cut, so the held write is never stored and the answer never comes. Each time the follow's
// retry on replica b, under the same change id, reaches one committed state: one record of the
// change, at the commit replica a stored where its answer was lost, both topics followed and both
// texts held.
func TestARetryOnAnotherReplicaAfterAStopReachesOneCommittedState(t *testing.T) {
	const (
		afterFirstStore = iota
		beforeCommit
		answerLost
	)
	r := newRig(t, rigConfig{})
	var stopAt atomic.Int32
	stopAt.Store(-1)
	var commitKey atomic.Pointer[string]
	held := make(chan *testnats.Withheld, 1)
	var a *replica
	a = r.start("a", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: func(ctx context.Context, subject string) {
		switch stopAt.Swap(-1) {
		case beforeCommit:
			held <- a.pinned.Withhold(*commitKey.Load(), "")
		case answerLost:
			status, err := (&bus.Client{Conn: r.operator}).StreamStatus(ctx, catchuptest.ContextRecordsStream, "")
			if err != nil {
				t.Errorf("read the bucket's last sequence before the commit: %v", err)
			}
			held <- a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, status.LastSequence+1)
		}
	}}})
	b := r.start("b", 2, replicaConfig{})
	topics := []string{alphaTopic, betaTopic}
	for index, stop := range []string{"after the first store of step 1", "after the last store of step 1, before the commit", "after a commit whose answer is lost"} {
		t.Run(stop, func(t *testing.T) {
			r := r.on(t)
			c := r.contextOf(1, rigSession, index)
			c.registered()
			headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
			commitKey.Store(&headKey)
			change := newChangeID()
			var w *testnats.Withheld
			if index == afterFirstStore {
				w = a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+collectionTopic(t, c.ctx, topics[1]), "")
			} else {
				stopAt.Store(int32(index))
			}
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()
			stopped := make(chan error, 1)
			go func() {
				_, err := catchup.CollectionFollowForTest(ctx, a.service, c.sid, c.ctx, change, topics)
				stopped <- err
			}()
			if w == nil {
				w = testwait.Receive(t, "replica a's commit", held)
			}
			defer w.Release()
			testwait.Receive(t, "the write past the stop held, or the stored commit's answer", w.Held())
			stored := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			a.pinned.Cut()
			w.Release()
			cancel()
			if err := testwait.Receive(t, "replica a's change to end at its stop", stopped); err == nil {
				t.Fatal("replica a's change answered across its stop")
			}
			a.pinned.Restore()
			awaitServing(t, r, a)
			commit, err := catchup.CollectionFollowForTest(testnats.Context(t), b.service, c.sid, c.ctx, change, topics)
			for range unavailableRetries {
				if refusal, refused := catchup.RefusalOf(err); !refused || refusal.Code != listenerwire.CatchupRefusalUnavailable {
					break
				}
				commit, err = catchup.CollectionFollowForTest(testnats.Context(t), b.service, c.sid, c.ctx, change, topics)
			}
			if err != nil || commit.Change != change {
				t.Fatalf("the retry on replica b answered %+v, %v; want the change's commit", commit, err)
			}
			var records []catchuptest.HeadRecord
			for _, record := range r.writer.Records(c.sid, c.ctx) {
				if record.Value != nil && record.Value.Change.ID == change {
					records = append(records, record)
				}
			}
			if len(records) != 1 || records[0].Seq != commit.Seq {
				t.Fatalf("the head subject holds %d records of the change, want one at the retry's answer %d", len(records), commit.Seq)
			}
			if index == answerLost && records[0].Revision != stored {
				t.Errorf("the retry answered the commit at revision %d, want the one replica a stored at %d", records[0].Revision, stored)
			}
			h := r.writer.Head(c.sid, c.ctx)
			for _, topic := range topics {
				digest, _ := native.TopicDigest(topic)
				if h.Value == nil || !slices.Contains(h.Value.Follows, digest) {
					t.Errorf("the retried follow left the head %+v, want %s followed", h, topic)
				}
				collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
			}
		})
	}
}
