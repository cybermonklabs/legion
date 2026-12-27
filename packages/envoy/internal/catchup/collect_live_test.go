//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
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
	"github.com/sjawhar/envoy/internal/id"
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
// short for a pass's real duration to count as scaled time. ended, where set, is told at the end of
// each hold, by a release or by the next hold, how far behind time.Now the hold kept the clock.
type passClock struct {
	held  atomic.Pointer[time.Time]
	ended func(span time.Duration)
}

func (c *passClock) now() time.Time {
	if held := c.held.Load(); held != nil {
		return *held
	}
	return time.Now()
}

func (c *passClock) hold() time.Time {
	at := time.Now()
	if before := c.held.Swap(&at); before != nil && c.ended != nil {
		c.ended(at.Sub(*before))
	}
	return at
}

func (c *passClock) release() {
	if before := c.held.Swap(nil); before != nil && c.ended != nil {
		c.ended(time.Since(*before))
	}
}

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

// budgetLeavesByItsTTL reports whether subject is a context's byte-budget key <ckey>.budget whose
// last message carries the budget's 6-hour Nats-TTL, or that has left already: no collection deletes
// that key, which goes by its own time to live (R7), so it can outlast the collection's markers.
func budgetLeavesByItsTTL(t *testing.T, r *rig, subject string) bool {
	t.Helper()
	ckey, found := strings.CutSuffix(strings.TrimPrefix(subject, "$KV."+native.ContextRecordsBucket+"."), ".budget")
	if !found || !native.IsLowerHex(ckey, 64) {
		return false
	}
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	ttl, err := time.ParseDuration(headerValueOf(msg.Header, "Nats-TTL"))
	return err == nil && ttl == 6*time.Hour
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
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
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
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{Refresh: time.Hour, Delete: 72 * time.Hour}))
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	attempt := collectionAttempt(t, collector, c.ctx)
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collected := r.writer.Head(rigSession, c.ctx)
	if collected.Value == nil || collected.Value.Collect == nil || collected.Value.Collect.Keys != 4 {
		t.Fatalf("collection record = %+v; want the head, authority, text and the text's follower index key counted", collected)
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
	follower, _ := indexKeysOf(t, c, "notifications.test.collect.retired", false)
	followerMarker := collectionDeleted(t, r, follower, "72h")
	if headMarker.Sequence <= topicMarker.Sequence || headMarker.Sequence <= partMarker.Sequence || headMarker.Sequence <= followerMarker.Sequence {
		t.Fatalf("head deletion %d was not last: text %d, authority %d, follower index key %d", headMarker.Sequence, topicMarker.Sequence, partMarker.Sequence, followerMarker.Sequence)
	}
	deleteSeq := r.writer.Landed(rigSession, c.ctx, headMarker.Sequence)
	if collectSeq := r.writer.Landed(rigSession, c.ctx, collected.Revision); deleteSeq <= collectSeq {
		t.Fatalf("head deletion position %d did not follow collection %d", deleteSeq, collectSeq)
	}
	other := r.contextOf(1, rigSession, 1)
	other.registered()
}

// A write of the head key that lands between the fourth step's read of it and its collection record
// refuses the record, and the step deletes nothing on the refused record: it takes the context's
// hold and runs again on the head the write left, within its attempt, so the unneeded key goes only
// after a record has landed on that head.
func TestCollectionCASLossRunsTheStepAgainAndDeletesOnlyAfterItsRecordLands(t *testing.T) {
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	attempt := collectionAttempt(t, collector, c.ctx)
	hold.arm(catchuptest.HeadKey(t, c.sid, c.ctx))
	done := make(chan error, 1)
	go func() { done <- attempt.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the collection record's append", hold.reached)
	const winner = "notifications.test.collect.winner"
	c.followed(winner)
	hold.end()
	if err := testwait.Receive(t, "the collection step's end", done); err != nil {
		t.Fatalf("collection over the head the follow moved = %v, want the held re-run to land its record", err)
	}
	digest, err := native.TopicDigest(winner)
	if err != nil {
		t.Fatal(err)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Collect == nil || !slices.Contains(h.Value.Follows, digest) {
		t.Fatalf("the head after the refused record is %+v, want the follow's head under the re-run's collection record", h)
	}
	if marker := collectionDeleted(t, r, key, "72h"); marker.Sequence <= h.Revision {
		t.Fatalf("the unneeded text was deleted at %d, before the collection record landed on the follow's head at %d", marker.Sequence, h.Revision)
	}
	holdsCounted(t, a.service, "landed")
}

func TestCollectionCASLossKeepsAnOrphanTopicOutOfTheCommittedFollow(t *testing.T) {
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	attempt := collectionAttempt(t, collector, c.ctx)
	hold.arm(catchuptest.HeadKey(t, c.sid, c.ctx))
	done := make(chan error, 1)
	go func() { done <- attempt.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the collection record's append", hold.reached)
	const winner = "notifications.test.collect.winner"
	digest, err := native.TopicDigest(winner)
	if err != nil {
		t.Fatal(err)
	}
	orphanDigest, err := native.TopicDigest(orphan)
	if err != nil {
		t.Fatal(err)
	}
	c.followed(winner)
	committed := r.writer.Head(c.sid, c.ctx)
	if committed.Value == nil {
		t.Fatalf("the head after the winner's follow is %+v, want its committed head", committed)
	}
	if got := committed.Value.Follows; !slices.Equal(got, []string{digest}) {
		t.Errorf("the committed follow holds digests %v, orphan %s included %v; want only winner %s", got, orphanDigest, slices.Contains(got, orphanDigest), digest)
	}
	hold.end()
	if err := testwait.Receive(t, "the collection step's end", done); err != nil {
		t.Fatalf("collection over the head the follow moved = %v, want the held re-run to land its record", err)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Collect == nil || !slices.Contains(h.Value.Follows, digest) {
		t.Fatalf("the head after the refused record is %+v, want the follow's head under the re-run's collection record", h)
	}
	if marker := collectionDeleted(t, r, key, "72h"); marker.Sequence <= h.Revision {
		t.Fatalf("the unneeded text was deleted at %d, before the collection record landed on the follow's head at %d", marker.Sequence, h.Revision)
	}
	holdsCounted(t, a.service, "landed")
}

// A change that stores again a text after the collection record, while the collector's delete of
// that text is in flight, keeps it: the delete is conditional on the revision the step read again.
// So does the follower index key of a topic the context left more than 72 hours ago, whose text the
// collector stored again for the registration's accepted set, when the follow follows that topic
// again while the text is young: the follow leaves the young text and stores the key again, and a
// delete of the key conditional on the revision read before the change, sent once the follow has
// committed as the collector sends its deletes, is refused, the key still names the context, and
// Dispatch's next read of that topic's followers lists it (case 9h). The topic is a `.>` form the
// read serves. The server stamps each stored time with the wall clock, so the replica's clock is
// held through the follow at an instant at which the text is younger than 24 hours and the key
// older, and through the read at the wall clock, at which the follow's records are as young as the
// server stored them.
func TestCollectionDeletesLoseToAChangeAfterTheCollectionRecord(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	clock := &collectionClock{}
	var held atomic.Pointer[time.Time]
	d := startDispatchCase(t, r, replicaConfig{now: func() time.Time {
		if at := held.Load(); at != nil {
			return *at
		}
		return clock.now()
	}})
	a := d.a
	c := r.contextOf(1, rigSession, 0)
	const topic = "notifications.test.collect.reclaimed"
	key := collectionTopic(t, c.ctx, topic)
	r.writer.WriteKey(key, []byte(topic), 0)
	left := followsForms[0] + ".>"
	c.registered(left)
	c.unfollowed(left)
	follower, _ := indexKeysOf(t, c, left, false)
	chosen := collectionPresent(t, r, follower)
	leftText := collectionTopic(t, c.ctx, left)
	registeredText := collectionPresent(t, r, leftText)
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	attempt := collectionAttempt(t, collector, c.ctx)
	deleting := a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+key, "KV-Operation: DEL")
	defer deleting.Release()
	done := make(chan error, 1)
	go func() { done <- attempt.Collect(testnats.Context(t)) }()
	awaitHeld(t, "the collector's delete of the text", deleting, done)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Collect == nil {
		t.Fatalf("the collector deletes a text before its collection record: %+v", h)
	}
	young := collectionPresent(t, r, leftText)
	if young.Sequence == registeredText.Sequence {
		t.Fatalf("the collector left the accepted set's text of %s at %d, want it stored again", left, young.Sequence)
	}
	at := young.Time.Add(24*time.Hour - young.Time.Sub(chosen.Time)/2)
	held.Store(&at)
	c.followed(topic, left)
	held.Store(nil)
	if text := collectionPresent(t, r, leftText); text.Sequence != young.Sequence {
		t.Fatalf("the follow stored the young text of %s again at %d, want it left at %d", left, text.Sequence, young.Sequence)
	}
	before := collectionPresent(t, r, key)
	marker := bus.SubjectWrite{Subject: chosen.Subject, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
	if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, marker, "", chosen.Sequence); !errors.Is(err, bus.ErrWrongLastSequence) {
		t.Errorf("the delete of the follower index key %s at %d, its revision before the follow, was answered %v; want it refused", follower, chosen.Sequence, err)
	}
	deleting.Release()
	if err := testwait.Receive(t, "the collection step's end", done); err != nil {
		t.Fatal(err)
	}
	after := collectionPresent(t, r, key)
	if before.Sequence != after.Sequence {
		t.Fatalf("late delete replaced the committed follow's text: before %d, after %d", before.Sequence, after.Sequence)
	}
	if sid, ctx, err := listenerwire.DecodeCatchupFollowerIndex(follower, collectionPresent(t, r, follower).Data); err != nil || sid != c.sid || ctx != c.ctx {
		t.Errorf("the follower index key of the topic followed again names %s.%s (%v), want the context %s.%s", sid, ctx, err, c.sid, c.ctx)
	}
	now := time.Now()
	held.Store(&now)
	want := []listenerwire.CatchupDispatchFollower{{SessionID: c.sid, Removable: true, Topics: []string{left}}}
	if page := followsPage(t, followers(t, d, followsRequest(followsForms...))); !reflect.DeepEqual(page.Followers, want) {
		t.Errorf("the next read of %s's followers lists %+v, want %+v", left, page.Followers, want)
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
			collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
			if kind == "creation with landed collect" {
				attempt := collectionAttempt(t, collector, cid)
				if err := attempt.Collect(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
				r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
				b := r.start("b", 2, replicaConfig{now: clock.now})
				collector = catchup.NewCollectorForTest(b.service, catchup.CollectionAges{})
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

// (g3): a context retired more than 72 hours ago, which followed a topic that holds a * token and
// one that does not, loses its follower and pattern index keys before its head, and registers again
// while the head key's delete marker stands: its creation record is stored conditional on the
// marker's revision, and the registration commits without waiting for the marker to expire.
func TestCollectionMarkersExpireAndRegistrationReplacesAStandingMarker(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	const plain, pattern = "notifications.test.collect.marker.plain", "notifications.test.collect.marker.*.pattern"
	c.registered(plain, pattern)
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{MarkerTTL: "10s"})
	collectionPass(t, collector)
	headKey, _ := native.ContextHeadKey(rigSession, c.ctx)
	marker := collectionDeleted(t, r, headKey, "10s")
	plainFollower, _ := indexKeysOf(t, c, plain, false)
	patternFollower, patternKey := indexKeysOf(t, c, pattern, true)
	for _, key := range []string{plainFollower, patternFollower, patternKey} {
		if deleted := collectionDeleted(t, r, key, "10s"); deleted.Sequence >= marker.Sequence {
			t.Errorf("the index key %s was deleted at %d, after the head at %d", key, deleted.Sequence, marker.Sequence)
		}
	}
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
			if !staysAfterCollection(subject) && !budgetLeavesByItsTTL(t, r, subject) {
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
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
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
	go func() { done <- catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}).Run(ctx) }()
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
		catchup.SetHooks(c, config.hooks)
		if config.now != nil {
			catchup.SetClock(c, config.now)
		}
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
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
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
	requirePartStored(c, request, askPart(c, verb, request))
}

// partAtMarkersEnd is collectionPart where the context's head delete marker expires about when the
// request runs. An expiry between the guard's read of the head key and the creation record's write
// costs the request one unavailable answer, and the client's retry reads no marker.
func partAtMarkersEnd(c *contextClient, verb listenerwire.CatchupVerb, request native.ContextPartRequest) {
	c.t.Helper()
	raw := askPart(c, verb, request)
	if refusal, err := native.DecodeContextRefusal(raw); err == nil && refusal.Refused == native.ContextRefusalUnavailable {
		raw = askPart(c, verb, request)
	}
	requirePartStored(c, request, raw)
}

func askPart(c *contextClient, verb listenerwire.CatchupVerb, request native.ContextPartRequest) []byte {
	c.t.Helper()
	body, err := native.EncodeContextPartRequest(request)
	if err != nil {
		c.t.Fatal(err)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), c.subject(verb), body)
	if err != nil {
		c.t.Fatal(err)
	}
	return msg.Data
}

func requirePartStored(c *contextClient, request native.ContextPartRequest, raw []byte) {
	c.t.Helper()
	answer, err := native.DecodeContextPartAnswer(raw)
	if err != nil || answer.Change != request.Change || answer.Stored != uint64(len(request.Items)) {
		c.t.Fatalf("part answer %q = %+v, %v", raw, answer, err)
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
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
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
			first := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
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
			collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAges{}))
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

// A collection of a retired head whose delete of authority part 0 is held back until a new
// registration of the context commits loses to that registration: the registration stores each part
// again, all older than textRestoreAge, so the held delete is refused, and the collection deletes no
// part and not the head. The old registration's text, whose delete went before the hold, stays
// deleted.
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	attempt := collectionAttempt(t, collector, c.ctx)
	part0, err := native.ContextAuthorityKeySubject(rigSession, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	deleting := a.pinned.Withhold(part0, "KV-Operation: DEL")
	defer deleting.Release()
	done := make(chan error, 1)
	go func() { done <- attempt.Collect(testnats.Context(t)) }()
	awaitHeld(t, "the collector's delete of authority part 0", deleting, done)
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
	collectionDeleted(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.old.registration"), "72h")
}

func TestCollectionAFollowPreparedBeforeItsRecordRetriesOnTheNewHead(t *testing.T) {
	commitPreparedBeforeItsRecord(t, preparedCommit{})
}

func TestCollectionARegistrationPreparedBeforeItsRecordRetriesOnTheNewHead(t *testing.T) {
	commitPreparedBeforeItsRecord(t, preparedCommit{registration: true})
}

func TestCollectionARegistrationPreparedBeforeItsCreationMarkerExpiredRetriesOnTheNewHead(t *testing.T) {
	commitPreparedBeforeItsRecord(t, preparedCommit{registration: true, expire: true})
}

func TestCollectionARegistrationPreparedBeforeItsCreationMarkerExpiredRetriesInParts(t *testing.T) {
	commitPreparedBeforeItsRecord(t, preparedCommit{registration: true, expire: true, parts: true})
}

func TestCollectionARegistrationPreparedBeforeItsCreationMarkerExpiredRetriesUnderASecondCollector(t *testing.T) {
	commitPreparedBeforeItsRecord(t, preparedCommit{registration: true, expire: true, next: true})
}

type preparedCommit struct {
	registration, expire, next, parts bool
}

func commitPreparedBeforeItsRecord(t *testing.T, row preparedCommit) {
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
	manifest := native.ContextManifest{Change: change, Kind: native.ContextChangeFollow, Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}}
	request, err := native.EncodeContextManifest(manifest)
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{MarkerTTL: "1s"})
	if row.next {
		first := collectionAttempt(t, collector, c.ctx)
		if err := first.Collect(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		r.writer.Landed(c.sid, c.ctx, r.writer.Head(c.sid, c.ctx).Revision)
		secondClock := &collectionClock{}
		b := r.start("b", 2, replicaConfig{now: secondClock.now, hooks: catchup.Hooks{RecordWriting: writing}})
		secondClock.advance(73 * time.Hour)
		collector = catchup.NewCollectorForTest(b.service, catchup.CollectionAges{MarkerTTL: "1s"})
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
		// collection deleted missing, stores it again and commits. It runs on a second
		// replica: the held follow keeps a's one change of the context until it is let go.
		b := r.start("b", 2, replicaConfig{now: clock.now, hooks: catchup.Hooks{RecordWriting: writing}})
		_, err := catchup.ContextManifestForTest(testnats.Context(t), b.service, c.sid, c.ctx, verb, manifest)
		if refusal := catchup.ContextRefusalForTest(change, err); err == nil || refusal.Refused != native.ContextRefusalTextMissing {
			t.Fatalf("the retried follow manifest after the collection = %+v, %v; want text_missing", refusal, err)
		}
		if answer, err := catchup.ContextPartForTest(testnats.Context(t), b.service, c.sid, c.ctx, verb, part); err != nil || answer.Stored != uint64(len(part.Items)) {
			t.Fatalf("the retried part request = %+v, %v; want its text stored", answer, err)
		}
		retried, err := catchup.ContextManifestForTest(testnats.Context(t), b.service, c.sid, c.ctx, verb, manifest)
		if err != nil || retried.Change != change {
			t.Fatalf("the follow manifest after its text was stored again = %+v, %v", retried, err)
		}
		close(release)
		raw := collectionReply(t, done)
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
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	staged, _ := native.ContextStagedKey(c.sid, c.ctx, change, 0)
	collectionDeleted(t, r, head, "72h")
	collectionDeleted(t, r, staged, "72h")
	collectionDeleted(t, r, collectionTopic(t, c.ctx, topic), "72h")
}

func TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations(t *testing.T) {
	const (
		secondSession      = "ses_collect_second"
		contextsPerSession = 4
	)
	var timingMu sync.Mutex
	changes := make(map[context.Context]time.Time)
	passes := make(map[context.Context]time.Time)
	var changesStarted, changesEnded int
	var changeTime, longestChange time.Duration
	phase, began := "startup", time.Now()
	phaseEnded := func() {
		timingMu.Lock()
		defer timingMu.Unlock()
		t.Logf("collection workload phase=%s elapsed=%s changes_started=%d changes_ended=%d changes_active=%d change_total=%s change_max=%s passes_active=%d",
			phase, time.Since(began), changesStarted, changesEnded, len(changes), changeTime, longestChange, len(passes))
	}
	defer func() { phaseEnded() }()
	r := newRig(t, rigConfig{sessions: []string{secondSession}, storeRoom: 112 << 20})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now, direct: true, hooks: catchup.Hooks{
		ChangeStarted: func(ctx context.Context, _, _ string) {
			timingMu.Lock()
			defer timingMu.Unlock()
			changes[ctx] = time.Now()
			changesStarted++
		},
		ChangeEnded: func(ctx context.Context, _, _ string) {
			timingMu.Lock()
			defer timingMu.Unlock()
			elapsed := time.Since(changes[ctx])
			delete(changes, ctx)
			changesEnded++
			changeTime += elapsed
			longestChange = max(longestChange, elapsed)
		},
		PassEntered: func(ctx context.Context) {
			timingMu.Lock()
			passes[ctx] = time.Now()
			timingMu.Unlock()
			t.Logf("collection workload pass_entered explicit=%t", catchup.CollectionPassOf(ctx) != nil)
		},
		PassExited: func(ctx context.Context) {
			timingMu.Lock()
			elapsed := time.Since(passes[ctx])
			delete(passes, ctx)
			timingMu.Unlock()
			t.Logf("collection workload pass_exited explicit=%t elapsed=%s", catchup.CollectionPassOf(ctx) != nil, elapsed)
		},
	}})
	clients := make([]*contextClient, 0, 8)
	for _, sid := range []string{rigSession, secondSession} {
		for index := range contextsPerSession {
			c := r.contextOf(1, sid, index)
			c.registered()
			clients = append(clients, c)
		}
	}
	phaseEnded()
	phase, began = "workers", time.Now()
	var workers sync.WaitGroup
	for sessionClients := range slices.Chunk(clients, contextsPerSession) {
		var registrations sync.Mutex
		for _, c := range sessionClients {
			workers.Add(1)
			go func() {
				defer workers.Done()
				started := time.Now()
				var lockWait, longestLockWait time.Duration
				var registrationsSent, cycles int
				defer func() {
					t.Logf("collection workload worker session=%s context=%s elapsed=%s cycles=%d registrations=%d registration_lock_wait_total=%s registration_lock_wait_max=%s",
						c.sid, c.ctx, time.Since(started), cycles, registrationsSent, lockWait, longestLockWait)
				}()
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
					raw := func() []byte {
						waiting := time.Now()
						registrations.Lock()
						waited := time.Since(waiting)
						lockWait += waited
						longestLockWait = max(longestLockWait, waited)
						registrationsSent++
						defer registrations.Unlock()
						raw := collectionManifest(c, listenerwire.CatchupVerbRegister, manifest)
						for range unavailableRetries {
							if refusal, err := native.DecodeContextRefusal(raw); err != nil || refusal.Refused != native.ContextRefusalUnavailable {
								break
							}
							raw = collectionManifest(c, listenerwire.CatchupVerbRegister, manifest)
						}
						return raw
					}()
					if result, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw); err != nil || result.Commit.Change != change {
						t.Errorf("staged registration %s = %q, %v", change, raw, err)
						return
					}
					cycles++
				}
			}()
		}
	}
	workers.Wait()
	phaseEnded()
	phase, began = "worker_outcome", time.Now()
	if t.Failed() {
		return
	}
	clock.advance(73 * time.Hour)
	phase, began = "collection", time.Now()
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{MarkerTTL: "1s"}))
	phaseEnded()
	phase, began = "expected_set", time.Now()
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
		const followed = "notifications.test.collect.registration.124"
		digest, _ := native.TopicDigest(followed)
		key, _ := native.ContextTopicKeySubject(c.sid, c.ctx, digest)
		wanted[key] = true
		follower, _ := indexKeysOf(t, c, followed, false)
		wanted["$KV."+native.ContextRecordsBucket+"."+follower] = true
		wanted[fenceSubject(t, c.sid)] = true
		wanted[slotSubject(t, c.sid)] = true
	}
	phaseEnded()
	phase, began = "marker_expiry_and_bucket_assertion", time.Now()
	bucketHoldsOnly(t, r, time.Second, wanted)
}

// bucketHoldsOnly waits until the deletion markers' time to live ttl and a margin have passed since
// now, and fails t unless the bucket's stream then holds one message, a value, on each subject of
// wanted, and no subject but those, the ones that stay after collection and the byte-budget keys
// that leave by their own time to live.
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
		case staysAfterCollection(subject), budgetLeavesByItsTTL(t, r, subject):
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
		collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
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
		awaitHeld(t, "the collector's head delete", held, done)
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
	if _, err := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}).ScanContext(testnats.Context(t), rigSession, "not-a-context"); err == nil {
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{MarkerTTL: "1s"})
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
	collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAges{MarkerTTL: "1s"}))
	if msg, held := collectionKey(t, r, key); held && len(msg.Header["KV-Operation"]) == 0 {
		t.Fatalf("crashed writer left an uncollectible orphan after the head marker expired: %+v", msg)
	}
}

// (c): a follow follows again a topic that the context left more than 72 hours before, whose text
// nothing needs. Its step 1 stores nothing, since the text's key holds a value. A pass's collection
// record has landed on the head before the follow, its delete of the text held; step 2 reads that
// head and then the text, more than 24 hours old, and stores it again fenced on the head. When the
// pass's delete lands between that read and the store, and the store's first send is lost, the
// store sent again carries the bytes step 2 read and puts the text back over the delete marker, and
// the follow commits on that attempt. When step 2's store lands first, the pass's delete, which
// expects the revision the pass read, is refused.
func TestCollectionRestoresAKeyDeletedAfterStepTwoReadIt(t *testing.T) {
	const topic = "notifications.test.collect.read.then.deleted"
	for _, deleteFirst := range []bool{true, false} {
		name := "the_store_lands_first"
		if deleteFirst {
			name = "the_delete_lands_first"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			c := r.contextOf(1, rigSession, 0)
			key := collectionTopic(t, c.ctx, topic)
			subject := "$KV." + native.ContextRecordsBucket + "." + key
			recordsSubject, err := native.ContextSubject(c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			headSubject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			landing, storing := newStepHold(recordsSubject), newStepHold(subject)
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
				LandingReading: func(ctx context.Context, subject string, _ uint64) { landing.at(ctx, subject) },
				BucketWriting:  storing.at,
			}})
			c.registered()
			c.followed(topic)
			c.unfollowed(topic)
			read := collectionPresent(t, r, key)
			clock.advance(73 * time.Hour)
			attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
			deleting := a.pinned.Withhold(subject, "KV-Operation: DEL")
			defer deleting.Release()
			collected := make(chan error, 1)
			go func() { collected <- attempt.Collect(testnats.Context(t)) }()
			awaitHeld(t, "the pass's delete of the text, after its collection record", deleting, collected)
			recorded := r.writer.Head(c.sid, c.ctx)
			if recorded.Value == nil || recorded.Value.Collect == nil {
				t.Fatalf("the head before the follow is %+v, want the pass's collection record", recorded)
			}

			landing.arm()
			request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{topic}}
			done := collectionAsync(c, listenerwire.CatchupVerbFollow, encode(t, request))
			testwait.Receive(t, "the follow's step 2 at its landing wait", landing.reached)
			if held := collectionPresent(t, r, key); held.Sequence != read.Sequence {
				t.Errorf("the follow's step 1 stored the text again at %d, want it left at %d: its key holds a value", held.Sequence, read.Sequence)
			}
			if deleteFirst {
				storing.arm()
			}
			landing.let()
			var marker bus.SubjectMessage
			if deleteFirst {
				testwait.Receive(t, "step 2's store again of the text, after its read", storing.reached)
				deleting.Release()
				if err := testwait.Receive(t, "the pass's collect", collected); err != nil {
					t.Fatal(err)
				}
				marker = collectionDeleted(t, r, key, "72h")
				lost := a.pinned.Withhold(subject, "")
				storing.let()
				testwait.Receive(t, "step 2's first send of the text", lost.Held())
				lost.Drop()
			}
			raw := collectionReply(t, done)
			if answer, err := native.DecodeContextCommitAnswer(raw); err != nil || answer.Change != request.Change {
				t.Fatalf("the follow whose text a pass chose to delete = %q, %v; want its commit, with no text_missing", raw, err)
			}
			if !deleteFirst {
				t.Logf("the follow committed the head at %d, with the pass's delete of the text still held", r.writer.Head(c.sid, c.ctx).Revision)
				deleting.Release()
				if err := testwait.Receive(t, "the pass's collect", collected); err != nil {
					t.Fatal(err)
				}
			}
			text := collectionPresent(t, r, key)
			if !bytes.Equal(text.Data, read.Data) {
				t.Errorf("the text holds %q, want the %q step 2 read", text.Data, read.Data)
			}
			if at := requireFencedOn(t, "step 2's store again of the text", text, headSubject, recorded.Revision); at != recorded.Revision {
				t.Errorf("step 2's store again of the text expects the head at %d, want the collection record's %d it read", at, recorded.Revision)
			}
			if deleteFirst && text.Sequence <= marker.Sequence {
				t.Errorf("step 2's store again of the text is at %d, want it after the pass's delete marker at %d", text.Sequence, marker.Sequence)
			}
			headKeysPresent(t, r, c.sid, c.ctx)
		})
	}
}

func TestCollectionRestoresUnfollowTextDeletedAfterStepTwoReadIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	c := r.contextOf(1, rigSession, 0)
	const topic = "notifications.test.collect.unfollow.read.then.deleted"
	key := collectionTopic(t, c.ctx, topic)
	subject := "$KV." + native.ContextRecordsBucket + "." + key
	headSubject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	storing := newStepHold(subject)
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketWriting: storing.at}})
	c.registered()
	c.followed(topic)
	c.unfollowed(topic)
	read := collectionPresent(t, r, key)
	clock.advance(73 * time.Hour)
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
	deleting := a.pinned.Withhold(subject, "KV-Operation: DEL")
	defer deleting.Release()
	collected := make(chan error, 1)
	go func() { collected <- attempt.Collect(testnats.Context(t)) }()
	awaitHeld(t, "the pass's delete of the text, after its collection record", deleting, collected)
	recorded := r.writer.Head(c.sid, c.ctx)
	if recorded.Value == nil || recorded.Value.Collect == nil {
		t.Fatalf("the head before the unfollow is %+v, want the pass's collection record", recorded)
	}

	storing.arm()
	request := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{topic}}
	done := collectionAsync(c, listenerwire.CatchupVerbUnfollow, encode(t, request))
	testwait.Receive(t, "the unfollow's step 2 refresh, after its text read", storing.reached)
	if held := collectionPresent(t, r, key); held.Sequence != read.Sequence {
		t.Fatalf("the text before the collector's delete is at %d, want the read value at %d", held.Sequence, read.Sequence)
	}
	deleting.Release()
	if err := testwait.Receive(t, "the pass's collect", collected); err != nil {
		t.Fatal(err)
	}
	marker := collectionDeleted(t, r, key, "72h")
	lost := a.pinned.Withhold(subject, "")
	defer lost.Drop()
	storing.let()
	testwait.Receive(t, "the unfollow's first refresh send", lost.Held())
	lost.Drop()

	raw := collectionReply(t, done)
	if answer, err := native.DecodeContextCommitAnswer(raw); err != nil || answer.Change != request.Change {
		t.Fatalf("the unfollow whose text a pass deleted = %q, %v; want its commit, with no text_missing", raw, err)
	}
	text := collectionPresent(t, r, key)
	if !bytes.Equal(text.Data, read.Data) {
		t.Errorf("the refreshed text holds %q, want the %q step 2 read", text.Data, read.Data)
	}
	if at := requireFencedOn(t, "the unfollow's text refresh", text, headSubject, recorded.Revision); at != recorded.Revision {
		t.Errorf("the unfollow's text refresh expects the head at %d, want the collection record's %d it read", at, recorded.Revision)
	}
	if text.Sequence <= marker.Sequence {
		t.Errorf("the unfollow's text refresh is at %d, want it after the pass's delete marker at %d", text.Sequence, marker.Sequence)
	}
	committed := r.writer.Head(c.sid, c.ctx)
	if committed.Value == nil || committed.Value.Change.ID != request.Change || committed.Value.Change.Kind != listenerwire.CatchupChangeUnfollow {
		t.Errorf("the head after the unfollow is %+v, want the unfollow change %s", committed, request.Change)
	}
	headKeysPresent(t, r, c.sid, c.ctx)
}

// stepHold holds, once armed, the first call it is handed for its subject, from a hook of the
// replica's, until the test lets it go or the call's context ends.
type stepHold struct {
	subject          string
	armed            atomic.Bool
	reached, release chan struct{}
}

func newStepHold(subject string) *stepHold {
	return &stepHold{subject: subject, reached: make(chan struct{}), release: make(chan struct{})}
}

func (h *stepHold) arm() { h.armed.Store(true) }

func (h *stepHold) let() { close(h.release) }

func (h *stepHold) at(ctx context.Context, subject string) {
	if subject != h.subject || !h.armed.CompareAndSwap(true, false) {
		return
	}
	close(h.reached)
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

func TestCollectionSettlesItsRecordAndHeadDelete(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.collect.settles")
	c.retired()
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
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
				collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAges{}))
			} else {
				waits := landingWaitsOf(t, b, "tail_check")
				tailUnavailable(t, "the first tail check after stopped replicas outlived retirement retention", c.tailCheck())
				awaitSyncLanded(t, r)
				tailChallenge(t, "the retry once its sync landed", native.ContextChallengeUnknown, c.tailCheck())
				collectionPresent(t, r, head)
				collectionPass(t, catchup.NewCollectorForTest(b.service, catchup.CollectionAges{}))
				if got := landingWaitsOf(t, b, "tail_check") - waits; got != 2 {
					t.Errorf("the tail checks and the pass after them counted %d landing waits under tail_check, want the two tail checks' two", got)
				}
			}
			collectionDeleted(t, r, head, "72h")
			collectionDeleted(t, r, collectionTopic(t, c.ctx, "notifications.test.collect.stopped.retirement"), "72h")
		})
	}
}

// A pass deletes a head only once its own collection record has landed. With the source paused, the
// fifth step waits landing_wait, once, and leaves the head, and the pass's next try waits no more:
// the judge of R7's wait rules sees that one wait, at the fifth step, armed for no longer than
// landing_wait.
func TestCollectionWaitsForItsOwnRecordBeforeDeletingTheHead(t *testing.T) {
	const landingWait = 250 * time.Millisecond
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	rules, hooks := &waitRecorder{}, catchup.Hooks{}
	rules.watch("a", &hooks)
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: hooks, env: []string{catchup.LandingWaitSetting + "=" + landingWait.String()}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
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
	rules.judge(t, landingWait)
	if got := rules.steps(); !slices.Equal(got, []int{5}) {
		t.Errorf("the pass waited for landing at the steps %v, want once, at the fifth", got)
	}
}

func TestCollectionDeletionMarkersLeaveTheBucket(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{MarkerTTL: "1s"}))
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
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
// the session's last head. Before the head's delete it removes the retired context's entry from the
// slot record.
func TestCollectionHeadDeleteWhoseAcknowledgementIsLostIsReadBack(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.writer.Landed(c.sid, c.ctx, r.writer.Head(c.sid, c.ctx).Revision)
	client := &bus.Client{Conn: r.operator}
	before, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "")
	if err != nil {
		t.Fatal(err)
	}
	slotKey, err := native.ContextSlotKey(c.sid)
	if err != nil {
		t.Fatal(err)
	}
	entryRemoved := before.LastSequence + 2
	headMarker := entryRemoved + 1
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
	slots := collectionPresent(t, r, slotKey)
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](slots.Data)
	if err != nil {
		t.Fatal(err)
	}
	if slots.Sequence != entryRemoved || slices.ContainsFunc(record.Slots, func(slot listenerwire.CatchupSlot) bool { return slot.Context == c.ctx }) {
		t.Fatalf("the slot record holds %+v at %d when the head's delete is stored, want the retired context's entry removed at %d", record, slots.Sequence, entryRemoved)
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
	slot := collectionDeleted(t, r, slotKey, "72h")
	if after.LastSequence != headMarker+2 || fence.Sequence != headMarker+1 || slot.Sequence != headMarker+2 {
		t.Fatalf("the collector wrote again after its unacknowledged head deletion: last sequence %d, the read-fence key's delete at %d and the slot record's at %d, want %d, %d and %d", after.LastSequence, fence.Sequence, slot.Sequence, headMarker+2, headMarker+1, headMarker+2)
	}
}

// A part request's store of a topic text with its follower index key, whose batch's acknowledgement
// is lost, is resolved by reading the keys back: the next attempt reads the head and both keys
// again, finds them stored, and stores nothing more. Beside the batch, the request writes only its
// context's byte budget: the charge before the batch and the refund of the store whose answer was
// lost.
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
	charged := before.LastSequence + 1
	stored := charged + 2
	ack := a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, stored)
	defer ack.Release()
	const topic = "notifications.test.collect.lost.acknowledgement"
	type partResult struct {
		answer native.ContextPartAnswer
		err    error
	}
	done := make(chan partResult, 1)
	published, pinned := len(a.subjects(t)), len(a.pinnedSubjects(t))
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
	follower, _ := indexKeysOf(t, c, topic, false)
	if text, f := collectionPresent(t, r, collectionTopic(t, c.ctx, topic)), collectionPresent(t, r, follower); text.Sequence != stored-1 || f.Sequence != stored {
		t.Fatalf("the text is at %d and its follower index key at %d, want the unacknowledged batch at %d and %d", text.Sequence, f.Sequence, stored-1, stored)
	}
	testwait.Until(t, "the part request's pending refunds to end", func() (int, bool) {
		n := catchup.PendingContextRefundsForTest(a.service)
		return n, n == 0
	})
	prefix := "$KV." + native.ContextRecordsBucket + "."
	text := prefix + collectionTopic(t, c.ctx, topic)
	index := prefix + follower
	budget := prefix + budgetKey(t, c)
	textWrites, indexWrites := 0, 0
	for _, subject := range slices.Concat(a.subjects(t)[published:], a.pinnedSubjects(t)[pinned:]) {
		if !strings.HasPrefix(subject, prefix) {
			continue
		}
		switch subject {
		case text:
			textWrites++
		case index:
			indexWrites++
		case budget:
		default:
			t.Errorf("the part request published on %s beside its unacknowledged batch, want only %s, %s and %s", subject, text, index, budget)
		}
	}
	if textWrites != 1 || indexWrites != 1 {
		t.Errorf("the part request published the text %d times and its follower index key %d times, want exactly one of each", textWrites, indexWrites)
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
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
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
			attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
			key := collectionTopic(t, c.ctx, topic)
			deleting := a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+key, "KV-Operation: DEL")
			defer deleting.Release()
			done := make(chan error, 1)
			go func() { done <- attempt.Collect(testnats.Context(t)) }()
			awaitHeld(t, "the collector's delete of the text", deleting, done)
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

// headerBlockBytes is the bytes header takes as a stream stores it, as the service counts them
// before it sends a write of envoy_context_records.
func headerBlockBytes(header map[string][]string) int { return catchup.HeaderBlockBytes(header) }

// The fenced stores of an authority part and a read fence each carry the head key's subject and its
// revision as their expectation, no expectation of the bucket stream's last sequence and no
// Envoy-Context-Head: read back from the stores, each header block, its revision at 20 digits, stays
// within R7's 256 bytes and the expectation's line of at most 2,048 bytes, also at the session-id
// bound of 1,905 bytes. A topic text and its follower and pattern index keys go in one batch under
// the same expectation, and each header block, its revision at 20 digits, stays within the batch's
// 256 bytes more: read back from one follow's batch at the session-id bound, and from a
// registration's, a text's first store and its store again. A staged part names its head key's
// subject in Envoy-Context-Head, and its block stays within the fenced bound at the session-id
// bound; so does the collector's store again of a text and of an authority part at the session-id
// bound, which expects its own key's revision and names the head in Envoy-Context-Head. The head a
// registration writes in its slot record's batch, read back at the session-id bound, carries the
// batch's headers, and its block stays within the 512 bytes of a message in a batch, every number
// in it at 20 digits; so does the head an activation writes in its slot record's batch at the
// session-id bound, and that batch's slot record, which carries the latch of the activated transfer
// at the move's place. The head key's TTL deletion marker expects its own key at the collection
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
		batchedFencedMax   = fencedHeaderMax + 256
		sourcedHeaderMax   = 4608
		headChargeMax      = 91250
		largestSequence    = "18446744073709551615"
	)
	longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	moving := strings.Repeat("m", native.NativeSessionIDMaxBytes)
	r := newRig(t, rigConfig{sessions: []string{longest, moving}})
	clock := &collectionClock{}
	histories := catchuptest.NewHistories()
	a := r.start("a", 0, replicaConfig{now: clock.now, histories: histories})
	c := r.contextOf(1, rigSession, 0)
	const topic = "notifications.test.collect.measured"
	c.registered(topic)
	headKey, _ := native.ContextHeadKey(c.sid, c.ctx)
	headSubject, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
	registered := collectionPresent(t, r, headKey)
	authority, _ := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	authorityPart := collectionPresent(t, r, authority)
	long := r.contextClient(1, longest, "person", catchuptest.CopyProject)
	const longPattern = "notifications.test.collect.*.measured"
	longHeadKey, _ := native.ContextHeadKey(long.sid, long.ctx)
	// The bucket keeps one message a key, so the registration's confirmation is held until the head
	// its slot record's batch wrote has been read back.
	confirmation := a.pinned.Withhold(catchuptest.HeadKey(t, long.sid, long.ctx), `"stream":"`+r.writer.RegistrationStream()+`"`)
	longRequest := long.registerRequest(topic, longPattern)
	longChallenge := challenged(t, "the registration at the session-id bound", long.registerWith(longRequest))
	longAnswer := askContextAsync[listenerwire.CatchupRegisterResult](long, listenerwire.CatchupVerbRegister, encode(t, acknowledging(longRequest, longChallenge.Challenge)))
	testwait.Receive(t, "the confirmation of the registration at the session-id bound", confirmation.Held())
	batchHead := collectionPresent(t, r, longHeadKey)
	confirmation.Release()
	if got := testwait.Receive(t, "the registration at the session-id bound", longAnswer); got.err != nil || got.answer.Result == nil {
		t.Fatalf("the registration at the session-id bound was answered %+v, %v; want a result", got.answer, got.err)
	}
	activating := r.contextClient(1, moving, "person", catchuptest.CopyProject)
	transferID := id.New()
	histories.Set(moving, moved(t, transferID))
	movingGate := &gate{t: t, r: r, sid: moving, keyState: native.TransferOpen}
	movingGate.put(movingGate.key(native.TransferOpen, transferID, ""))
	activationConfirmation := a.pinned.Withhold(catchuptest.HeadKey(t, activating.sid, activating.ctx), `"stream":"`+r.writer.RegistrationStream()+`"`)
	activatingRequest := activating.registerRequest(topic)
	activatingChallenge := challenged(t, "the activation at the session-id bound", activating.registerWith(activatingRequest))
	activatingAnswer := askContextAsync[listenerwire.CatchupRegisterResult](activating, listenerwire.CatchupVerbRegister, encode(t, acknowledging(activatingRequest, activatingChallenge.Challenge)))
	testwait.Receive(t, "the confirmation of the activation at the session-id bound", activationConfirmation.Held())
	activatingHeadKey, _ := native.ContextHeadKey(activating.sid, activating.ctx)
	activatingSlotKey, _ := native.ContextSlotKey(activating.sid)
	activationHead, activationSlots := collectionPresent(t, r, activatingHeadKey), collectionPresent(t, r, activatingSlotKey)
	activationConfirmation.Release()
	if got := testwait.Receive(t, "the activation at the session-id bound", activatingAnswer); got.err != nil || got.answer.Result == nil || got.answer.Result.Transfer == nil || got.answer.Result.Transfer.ID != transferID {
		t.Fatalf("the activation at the session-id bound was answered %+v, %v; want a result activating transfer %s", got.answer, got.err, transferID)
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
	longPatternDigest, _ := native.TopicDigest(longPattern)
	longPatternTextKey, _ := native.ContextTopicKey(long.sid, long.ctx, longPatternDigest)
	longFollowerKey, longPatternKey := indexKeysOf(t, long, longPattern, true)
	longFollower, longPatternIndex := collectionPresent(t, r, longFollowerKey), collectionPresent(t, r, longPatternKey)
	requireOneBatch(t, "the index keys at the session-id bound", collectionPresent(t, r, longPatternTextKey), longFollower, longPatternIndex)
	const longFollowed = "notifications.test.collect.*.batched"
	long.followed(longFollowed)
	longFollowedDigest, _ := native.TopicDigest(longFollowed)
	longFollowedTextKey, _ := native.ContextTopicKey(long.sid, long.ctx, longFollowedDigest)
	longFollowedFKey, longFollowedWKey := indexKeysOf(t, long, longFollowed, true)
	followedText, followedF, followedW := collectionPresent(t, r, longFollowedTextKey), collectionPresent(t, r, longFollowedFKey), collectionPresent(t, r, longFollowedWKey)
	requireOneBatch(t, "the follow's batch at the session-id bound", followedText, followedF, followedW)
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
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
	marker := collectionDeleted(t, r, headKey, "72h")
	synced := collectionPresent(t, r, native.ContextSyncKey)
	againText, againAuthority := collectionPresent(t, r, longTextKey), collectionPresent(t, r, longAuthorityKey)
	for _, row := range []struct {
		name          string
		before, after bus.SubjectMessage
	}{
		{"the text at the session-id bound", longText, againText},
		{"the authority part at the session-id bound", longAuthority, againAuthority},
	} {
		if row.after.Sequence <= row.before.Sequence || !bytes.Equal(row.after.Data, row.before.Data) {
			t.Errorf("%s holds %q at %d after the pass, want its bytes %q stored again after %d", row.name, row.after.Data, row.after.Sequence, row.before.Data, row.before.Sequence)
		}
		if own := headerValueOf(row.after.Header, jetstream.ExpectedLastSubjSeqHeader); own != strconv.FormatUint(row.before.Sequence, 10) || headerValueOf(row.after.Header, jetstream.ExpectedLastSubjSeqSubjHeader) != "" {
			t.Errorf("the collector's store again of %s carries %v, want its own key's revision %d as its expectation and no expectation of the head", row.name, row.after.Header, row.before.Sequence)
		}
	}
	if len(created.Data) > listenerwire.CatchupTopicMaxBytes {
		t.Errorf("the topic text holds %d bytes, past %d", len(created.Data), listenerwire.CatchupTopicMaxBytes)
	}
	for _, row := range []struct {
		name string
		msg  bus.SubjectMessage
		head string
		max  int
	}{
		{"the text's create", created, headSubject, batchedFencedMax},
		{"the text's refresh", refreshed, headSubject, batchedFencedMax},
		{"the authority part", authorityPart, headSubject, fencedHeaderMax},
		{"the text at the session-id bound", longText, longHead, batchedFencedMax},
		{"the authority part at the session-id bound", longAuthority, longHead, fencedHeaderMax},
		{"the read fence", fence, headSubject, fencedHeaderMax},
		{"the read fence at the session-id bound", longFence, longHead, fencedHeaderMax},
		{"the follower index key at the session-id bound", longFollower, longHead, batchedFencedMax},
		{"the pattern index key at the session-id bound", longPatternIndex, longHead, batchedFencedMax},
		{"the follow's text at the session-id bound", followedText, longHead, batchedFencedMax},
		{"the follow's follower index value at the session-id bound", followedF, longHead, batchedFencedMax},
		{"the follow's pattern index value at the session-id bound", followedW, longHead, batchedFencedMax},
	} {
		if at := requireFencedOn(t, row.name, row.msg, row.head, 1); at >= row.msg.Sequence {
			t.Errorf("%s at %d expects the head at %d, not one before it", row.name, row.msg.Sequence, at)
		}
		if named := headerValueOf(row.msg.Header, contextHeadHeader); named != "" {
			t.Errorf("%s carries %s %q, want no head-naming header on a store fenced on the head", row.name, contextHeadHeader, named)
		}
		batched := headerValueOf(row.msg.Header, "Nats-Batch-Id") != ""
		if batched != (row.max == batchedFencedMax) {
			t.Errorf("%s carries %v, batched %t, want batched %t", row.name, row.msg.Header, batched, row.max == batchedFencedMax)
		}
		largest := map[string][]string{}
		for name, values := range row.msg.Header {
			largest[name] = values
		}
		largest[jetstream.ExpectedLastSubjSeqHeader] = []string{largestSequence}
		block, atLargest := headerBlockBytes(row.msg.Header), headerBlockBytes(largest)
		t.Logf("%s: header block %d bytes (%d with a 20-digit revision), headers %v", row.name, block, atLargest, row.msg.Header)
		if atLargest > row.max {
			t.Errorf("%s takes a header block of %d bytes at a 20-digit revision, past %d", row.name, atLargest, row.max)
		}
	}
	for _, row := range []struct {
		name string
		msg  bus.SubjectMessage
		head string
	}{
		{"the staged part", staged, otherHeadSubject},
		{"the staged part at the session-id bound", longStaged, longHead},
		{"the collector's store again of the text at the session-id bound", againText, longHead},
		{"the collector's store again of the authority part at the session-id bound", againAuthority, longHead},
	} {
		if named := headerValueOf(row.msg.Header, contextHeadHeader); named != row.head {
			t.Errorf("%s at %d carries %v, want %s naming %s", row.name, row.msg.Sequence, row.msg.Header, contextHeadHeader, row.head)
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
	if head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](activationHead.Data); err != nil || head.Registration.Transfer == nil || head.Registration.Transfer.ID != transferID {
		t.Errorf("the head of the activation at the session-id bound at %d is %+v, %v; want the activation of transfer %s", activationHead.Sequence, head, err, transferID)
	}
	wantLatch := listenerwire.CatchupSlotLatch{Transfer: transferID, Place: moved(t, transferID).NewestMove.Place}
	if slots, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](activationSlots.Data); err != nil || slots.Latch == nil || *slots.Latch != wantLatch {
		t.Errorf("the slot record of the activation at the session-id bound at %d is %+v, %v; want the latch %+v", activationSlots.Sequence, slots, err, wantLatch)
	}
	for _, row := range []struct {
		name string
		msg  bus.SubjectMessage
	}{
		{"the head of the activation's batch at the session-id bound", activationHead},
		{"the slot record of the activation's batch at the session-id bound", activationSlots},
	} {
		if headerValueOf(row.msg.Header, "Nats-Batch-Id") == "" {
			t.Errorf("%s at %d carries %v, want the batch's headers", row.name, row.msg.Sequence, row.msg.Header)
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
		if atLargest > batchHeaderMax {
			t.Errorf("%s takes a header block of %d bytes with every number at 20 digits, past %d", row.name, atLargest, batchHeaderMax)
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
	return catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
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

// A due head whose own record has left ENVOY_NOTIFICATIONS by age, in a quiet bucket whose only due
// work is its retired context's old text (case 26a): an hour past the delete age after the
// retirement no read proves the head, so the pass's fallback sync, a settling write, proves it, and
// the pass collects the text and the head.
func TestTheFallbackSyncProvesADueHeadAndThePassCollects(t *testing.T) {
	runScaledCase(t, case26a)
}
func case26a(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	a := s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	s.at(recordStoredAt(t, r, c), s.deleteHours()+1)
	testwait.Until(t, "the head subject's records to leave ENVOY_NOTIFICATIONS by age", func() (int, bool) {
		left := len(r.writer.Records(c.sid, c.ctx))
		return left, left == 0
	})
	synced, _ := collectionKey(t, r, native.ContextSyncKey)
	before := collectionWaits(t, a)
	s.pass()
	if waits := collectionWaits(t, a) - before; waits > 2 {
		t.Errorf("the pass counted %v landing waits, want at most two", waits)
	}
	if sync, held := collectionKey(t, r, native.ContextSyncKey); !held || sync.Sequence <= synced.Sequence {
		t.Errorf("the pass stored no fallback sync: h.sync holds %+v, %v, before %d", sync, held, synced.Sequence)
	}
	s.deleted(collectionTopic(t, c.ctx, alphaTopic))
	s.headMarked(c.ctx)
}

// A replica that wrote the collection record of an abandoned creation head and deleted its keys,
// but stopped before its head delete, leaves a head younger than the scan's cutoff at the refresh
// age (case 26b): the next pass, on another replica whose first pass ran before the creation, so it
// meets the head only by the head-key read past that cutoff, deletes it, with no wait of the refresh
// or the delete age.
func TestTheNextPassDeletesAHeadLeftWithItsCollectionRecordPastTheScanCutoff(t *testing.T) {
	runScaledCase(t, case26b)
}
func case26b(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	a := s.start("a", 0, replicaConfig{})
	b := s.start("b", 2, replicaConfig{})
	s.pass(b)
	cid, key := abandonedCreation(t, r, 0)
	headKey, err := native.ContextHeadKey(rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	written := collectionPresent(t, r, headKey)
	r.writer.Landed(rigSession, cid, written.Sequence)
	s.at(written.Time, s.deleteHours()+1)
	before := collectorWaits(t, a)
	s.steps(a, func(ctx context.Context, collector *catchup.CollectorForTest) error {
		first, err := collector.Scan(ctx)
		if err != nil {
			return err
		}
		for _, step := range []func(context.Context) error{first.Prove, first.Fallback, first.Collect} {
			if err := step(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	waitedAtMostTwice(t, a, "the first replica's pass", before)
	s.deleted(key)
	if h := r.writer.Head(rigSession, cid); h.Creation == nil || h.Creation.Collect == nil {
		t.Fatalf("the first replica left the head %+v, want its collection record", h)
	}
	s.pass(b)
	s.headMarked(cid)
}

// The source stops after a collection record and resumes three and a half hours later, short of the
// refresh age, with keys of contexts proved before the outage due meanwhile (case 26c). A pass half
// an hour past the delete age after an early text of a registered context deletes it and writes a
// collection record on that head, which lands; then the source stops. Two hours after the early
// text, the registration's old text and a retirement were written: the first pass of the outage
// after they are due proves both heads by that record, the last sourced revision, deletes the old
// text and the retirement's texts on time, and writes the retirement's collection record, which
// cannot land, so each pass of the outage keeps that head, waiting at most twice; the first pass
// after the source resumes deletes it.
func TestProvedContextsLoseTheirKeysOnTimeThroughASourceOutageAndTheirHeadsAfterIt(t *testing.T) {
	runScaledCase(t, case26c)
}
func case26c(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	s.start("a", 0, replicaConfig{})
	proved := r.contextOf(1, rigSession, 0)
	proved.registered(alphaTopic)
	early := orphanText(t, r, proved.ctx, "notifications.test.collect.outage.early")
	earlyAt := collectionPresent(t, r, early).Time
	s.at(earlyAt, 2)
	orphan := orphanText(t, r, proved.ctx, "notifications.test.collect.outage.orphan")
	retired := r.contextOf(1, rigSession, 1)
	retired.registered(betaTopic)
	retired.retired()
	retiredAt := recordStoredAt(t, r, retired)
	landedHead(t, r, proved)
	s.at(earlyAt, s.deleteHours()+0.5)
	s.pass()
	s.deleted(early)
	recorded := r.writer.Head(proved.sid, proved.ctx)
	if recorded.Value == nil || recorded.Value.Collect == nil {
		t.Fatalf("the pass that deleted the early text left the head %+v, want its collection record", recorded)
	}
	r.writer.Landed(proved.sid, proved.ctx, recorded.Revision)
	pauseHeadSource(t, r, 1)
	defer resumeHeadSource(t, r, 1)
	stopped := time.Now()
	const outage = 3.5
	for hour := 0; ; hour++ {
		at := retiredAt.Add(time.Duration((s.deleteHours() + 0.5 + float64(hour)) * float64(s.c.hour)))
		if s.since(stopped, at) >= outage {
			break
		}
		s.at(at, 0)
		s.pass()
		if hour == 0 {
			s.deleted(orphan)
			s.deleted(collectionTopic(t, retired.ctx, betaTopic))
		}
		if h := r.writer.Head(retired.sid, retired.ctx); h.Marker || h.Value == nil || h.Value.Collect == nil {
			t.Fatalf("the pass %d hours into the outage left the retirement's head %+v, want its collection record kept", hour, h)
		}
	}
	s.at(stopped, outage)
	resumeHeadSource(t, r, 1)
	s.pass()
	s.headMarked(retired.ctx)
}

// A context written every few minutes still loses its due text (case 26d): the case's shortest
// interval, a quarter of an hour, after the scan, and again a quarter of an hour later, a follow
// moves its head between the scan and the second step, and a quarter of an hour after that an
// unfollow moves it between the second step and the fourth, which proves the newer head by its own
// record and decides from it. The clock stands at each step's start.
func TestAContextWrittenEveryFewMinutesStillLosesItsDueText(t *testing.T) {
	runScaledCase(t, case26d)
}
func case26d(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	a := s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	orphan := orphanText(t, r, c.ctx, "notifications.test.collect.busy.orphan")
	s.at(collectionPresent(t, r, orphan).Time, s.deleteHours()+1)
	apart := s.c.shortest.Hours()
	before := collectorWaits(t, a)
	scanned := time.Now()
	var p *catchup.CollectionPassForTest
	step := func(what string, run func(context.Context) error) {
		t.Helper()
		s.clock.hold()
		defer s.clock.release()
		if err := s.measured(run); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		s.noTimeout()
	}
	step("the scan", func(ctx context.Context) (err error) {
		p, err = s.collector(a).Scan(ctx)
		return err
	})
	for i, topic := range []string{betaTopic, gammaTopic} {
		s.at(scanned, float64(i+1)*apart)
		c.followed(topic)
		step("the second step", p.Prove)
	}
	step("the third step", p.Fallback)
	s.at(scanned, 3*apart)
	c.unfollowed(betaTopic)
	step("the fourth step", p.Collect)
	waitedAtMostTwice(t, a, "the pass across the context's writes", before)
	s.deleted(orphan)
	collectionPresent(t, r, collectionTopic(t, c.ctx, gammaTopic))
	collectionPresent(t, r, collectionTopic(t, c.ctx, betaTopic))
}

// After a restore of ENVOY_NOTIFICATIONS alone, which attaches the next epoch's consumer (case 26g),
// a pass proves by reads the head a follow wrote after it, whose record came through that consumer:
// its epoch is read from the consumer the source names, not from the bucket's recovery chain, which
// names none. The follow comes two hours after the context's old text, so its record is still in
// the stream when the text is due. The pass makes no landing wait and deletes the old text.
func TestAPassAfterANotificationsRestoreProvesLandingThroughTheSourcesConsumer(t *testing.T) {
	runScaledCase(t, case26g)
}
func case26g(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	a := s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	landedHead(t, r, c)
	orphan := orphanText(t, r, c.ctx, "notifications.test.collect.restored.orphan")
	orphanAt := collectionPresent(t, r, orphan).Time
	s.at(orphanAt, 2)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-notifications-recovery", PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID: "notifications-after-restore", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	catchuptest.AttachHeadSource(t, r.cluster, 2, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+1)
	c.followed(betaTopic)
	landedHead(t, r, c)
	s.at(orphanAt, s.deleteHours()+1)
	before := collectionWaits(t, a)
	s.pass()
	if waits := collectionWaits(t, a) - before; waits != 0 {
		t.Errorf("the pass counted %v landing waits, want none: the head's record came through the source's consumer", waits)
	}
	s.deleted(orphan)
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

// scaledHoldRig is collectionHoldRig on the scaled rig of t's case: the old text is written two
// hours before the registration, whose record is then still in the stream an hour past the delete
// age after the text, where the rig returns.
func scaledHoldRig(t *testing.T, scale time.Duration, hooks catchup.Hooks) (*rig, *scaledCollection, *replica, *contextClient, *logtest.Recorder, string) {
	t.Helper()
	r, s := newScaledCollectionRig(t, scale)
	logs := &logtest.Recorder{}
	a := s.start("a", 0, replicaConfig{hooks: hooks, logger: slog.New(logs)})
	c := r.contextOf(1, rigSession, 0)
	orphan := orphanText(t, r, c.ctx, "notifications.test.collect.hold.orphan")
	orphanAt := collectionPresent(t, r, orphan).Time
	s.at(orphanAt, 2)
	c.registered(alphaTopic)
	landedHead(t, r, c)
	s.at(orphanAt, s.deleteHours()+1)
	return r, s, a, c, logs, orphan
}

// attempt is collectionAttempt of replica a's collection, its steps measured.
func (s *scaledCollection) attempt(a *replica, cid string) *catchup.CollectionPassForTest {
	s.t.Helper()
	var p *catchup.CollectionPassForTest
	if err := s.measured(func(ctx context.Context) error {
		var err error
		if p, err = s.collector(a).ScanContext(ctx, rigSession, cid); err != nil {
			return err
		}
		for _, step := range []func(context.Context) error{p.Prove, p.Fallback} {
			if err := step(ctx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		s.t.Fatalf("a collection attempt on %s: %v", cid, err)
	}
	return p
}

// keptLossMark fails t unless the head of c is lost, the loss mark at revision.
func keptLossMark(t *testing.T, r *rig, c *contextClient, revision uint64, what string) {
	t.Helper()
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != revision || h.Value == nil || h.Value.Lost != listenerwire.CatchupLostKept {
		t.Errorf("%s left the head %+v, want its loss mark at %d", what, h, revision)
	}
}

// A writer hold with a restore of the bucket across a collection pass's fourth step on one context
// (case 26k). In this first run the step reads the head and the bucket's identity on the replica's
// pinned connection and is held before its collection record; the restore ends one revision below
// the head and writes its loss mark at the head's revision, and the hold ends with that connection
// gone. The held record answers bus.ErrConnectionEnded or bus.ErrUnacknowledged, is never sent on
// the reconnecting connection, and the head keeps its loss mark; the next pass reads it again on the
// replica's next pinned connection, and its collection record keeps lost. writerHold stores the old
// text again with the server's time of the restore, so the next pass comes an hour past the delete
// age after it. The held record may reach the request timeout, the fault the case plants; any other
// request that does puts the run off its schedule.
func TestACollectionStepAcrossAWriterHoldEndsWithItsPinnedConnection(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		hold := newBucketHold()
		r, s, a, c, logs, _ := scaledHoldRig(t, scale, catchup.Hooks{BucketWriting: hold.writing})
		t.Cleanup(hold.end)
		before := collectorWaits(t, a)
		s.clock.hold()
		p := s.attempt(a, c.ctx)
		headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
		hold.arm(headKey)
		held := s.holds(a, bus.TimedStore, headKey)
		relayed, storeStart := a.pinned.Relayed(), len(a.subjects(t))
		done := make(chan error, 1)
		go func() { done <- p.Collect(held.step(testnats.Context(t))) }()
		testwait.Receive(t, "the collection record's append", hold.reached)
		lost := r.writer.Head(c.sid, c.ctx)
		logged := len(logs.Records())
		writerHold(t, r, c, listenerwire.CatchupLostKept)
		restored := time.Now()
		awaitServing(t, r, a)
		hold.end()
		if err := testwait.Receive(t, "the held step's end", done); !errors.Is(err, bus.ErrConnectionEnded) && !errors.Is(err, bus.ErrUnacknowledged) {
			t.Errorf("the held collection record answered %v, want %v or %v", err, bus.ErrConnectionEnded, bus.ErrUnacknowledged)
		}
		s.clock.release()
		if !heldWriteEnded(logs.Records()[logged:]) {
			t.Errorf("the replica logged no step that ended with %v or %v", bus.ErrConnectionEnded, bus.ErrUnacknowledged)
		}
		keptLossMark(t, r, c, lost.Revision, "the held collection record")
		if n := countOf(a.subjects(t)[storeStart:], headKey); n != 0 {
			t.Errorf("the replica published %s %d times on its reconnecting connection, want none", headKey, n)
		}
		waitedAtMostTwice(t, a, "the pass held before its collection record", before)
		s.at(restored, s.deleteHours()+1)
		s.pass()
		if got := a.pinned.Relayed(); got != relayed+1 {
			t.Errorf("the pinned proxy relayed %d connections after the next pass and %d before the held step, want one replacement", got, relayed)
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Lost != listenerwire.CatchupLostKept || h.Value.Collect == nil {
			t.Errorf("the next pass left the head %+v, want its collection record keeping lost", h)
		}
	})
}

// The second run of (26k): the writer hold falls between the second step's proof and the fourth
// step, which reads the bucket's new identity and leaves the context.
func TestACollectionStepAcrossAWriterHoldBetweenTheProofAndTheFourthStepLeavesTheContext(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s, a, c, _, orphan := scaledHoldRig(t, scale, catchup.Hooks{})
		before := collectorWaits(t, a)
		s.clock.hold()
		defer s.clock.release()
		p := s.attempt(a, c.ctx)
		lost := r.writer.Head(c.sid, c.ctx)
		writerHold(t, r, c, listenerwire.CatchupLostKept)
		awaitServing(t, r, a)
		if err := s.measured(p.Collect); err == nil {
			t.Error("the fourth step after the restore answered no error, want the context left to the next pass")
		}
		keptLossMark(t, r, c, lost.Revision, "the fourth step after the restore")
		waitedAtMostTwice(t, a, "the pass across the restore", before)
		collectionPresent(t, r, orphan)
	})
}

// reuseRevisionsFrom restores the bucket's stream from archive, a snapshot taken while its last
// sequence was from - 1, every proxy of the rig cut meanwhile, so the bucket keeps each message below
// from with its own sequence and stored time and its next write takes revision from again, and
// attaches the next epoch's source from there. restored names the restore in a recovery record,
// which gives the bucket a new identity; otherwise the stream keeps its identity.
func reuseRevisionsFrom(t *testing.T, r *rig, archive testnats.StreamSnapshot, from uint64, restored bool) {
	t.Helper()
	var recovery func(previous string, boundary, epoch uint64)
	if restored {
		recovery = func(previous string, boundary, epoch uint64) { writeBucketRecovery(t, r, previous, boundary, epoch) }
	}
	reuseRevisionsWith(t, r, archive, from, recovery)
}

// reuseRevisionsWith is reuseRevisionsFrom with recovery, where not nil, writing the restore's
// recovery record before any proxy reconnects, so no replica reads the restored stream under its
// old identity.
func reuseRevisionsWith(t *testing.T, r *rig, archive testnats.StreamSnapshot, from uint64, recovery func(previous string, boundary, epoch uint64)) {
	t.Helper()
	ctx := testnats.Context(t)
	proxies := r.proxies()
	for _, proxy := range proxies {
		proxy.Cut()
	}
	previous := r.writer.ContextRecordsIdentity()
	notifications := r.streamInfo(bus.Stream).Config
	epoch := nextHeadEpoch(t, notifications.Sources)
	notifications.Sources = nil
	if _, err := r.js.UpdateStream(ctx, notifications); err != nil {
		t.Fatalf("take the source off %s: %v", bus.Stream, err)
	}
	if err := r.js.DeleteStream(ctx, catchuptest.ContextRecordsStream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("delete %s: %v", catchuptest.ContextRecordsStream, err)
	}
	r.cluster.AwaitMetaApplied(t)
	if err := testnats.RestoreStream(ctx, r.operator, catchuptest.ContextRecordsStream, archive); err != nil {
		t.Fatalf("restore %s: %v", catchuptest.ContextRecordsStream, err)
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
	if last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; last != from-1 {
		t.Fatalf("the restored %s ends at %d, want %d", catchuptest.ContextRecordsStream, last, from-1)
	}
	if recovery != nil {
		recovery(previous, from-1, epoch)
	}
	catchuptest.AttachHeadSource(t, r.cluster, epoch, from)
	for _, proxy := range proxies {
		proxy.Restore()
	}
}

func TestAKeyStoredYoungAtAReusedRevisionAfterARestoreIsNotDeleted(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) { case26m(t, scale, true) })
}

func TestAKeyStoredYoungAtAReusedRevisionUnderTheSameIdentityIsNotDeleted(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) { case26m(t, scale, false) })
}

// A writer hold that restores the bucket with reused revisions falls between a pass's scan and its
// work on one context, and a text the scan found old is stored again at its reused revision with a
// young value (case 26m). The restore is of a snapshot taken just before the old text, which keeps
// each message's stored time. The pass's clock stands at its scan, an hour past the delete age after
// the old text, and the young value is stored after it. After a restore, whose new identity the
// fourth step reads, the step leaves the context; when the stream keeps its identity, the step reads
// the key's revision and stored time again and keeps the young text. Either way the text stays. That
// read, held at the proxy, may reach the request timeout, the fault the case plants; any other
// request that does fails the case.
func case26m(t *testing.T, scale time.Duration, restored bool) {
	r, s := newScaledCollectionRig(t, scale)
	a := s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	landedHead(t, r, c)
	archive, err := testnats.SnapshotStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	const topic = "notifications.test.collect.reused.orphan"
	key := orphanText(t, r, c.ctx, topic)
	old := collectionPresent(t, r, key)
	s.at(old.Time, s.deleteHours()+1)
	before := collectorWaits(t, a)
	s.clock.hold()
	defer s.clock.release()
	p := s.attempt(a, c.ctx)
	reuseRevisionsFrom(t, r, archive, old.Sequence, restored)
	young := []byte(topic)
	if revision := r.writer.WriteKey(key, young, 0); revision != old.Sequence {
		t.Fatalf("the young text took revision %d, want the reused %d", revision, old.Sequence)
	}
	awaitServing(t, r, a)
	storeStart, pinnedStart := len(a.subjects(t)), len(a.pinnedSubjects(t))
	keyRead := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
	held := s.holds(a, bus.TimedRead, "$KV."+native.ContextRecordsBucket+"."+key)
	held.at(keyRead)
	defer keyRead.Release()
	done := make(chan error, 1)
	go func() {
		done <- s.measured(func(ctx context.Context) error { return p.Collect(held.step(ctx)) })
	}()
	if !restored {
		select {
		case <-keyRead.Held():
		case err := <-done:
			t.Fatalf("the fourth step ended (%v) with no read of the key's revision and stored time on its pinned connection", err)
		case <-testnats.Context(t).Done():
			t.Fatal("the fourth step did not read the key again")
		}
		held.release()
	}
	err = testwait.Receive(t, "the fourth step's end", done)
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

// A collection pass stores nothing once the replica's hub check refuses, though the pass started
// while the check passed: the test holds the pass at its start, has the check refuse and lets it go,
// over a bucket that holds something for each kind of its stores, and the pass publishes no write and
// leaves the bucket as it was. Once the check passes, the next pass creates the generation key,
// confirms the unconfirmed registration, stores the needed text again, and collects the retired
// context and the abandoned creation.
func TestACollectionPassStoresNothingOnceTheHubCheckRefuses(t *testing.T) {
	var refuse, once atomic.Bool
	started, release, ended := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now, hubGate: refusingHubGate(t, &refuse), hooks: catchup.Hooks{
		PassEntered: func(context.Context) {
			if once.CompareAndSwap(false, true) {
				close(started)
				<-release
			}
		},
		PassExited: func(context.Context) { ended <- struct{}{} },
	}})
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
	cid, _ := abandonedCreation(t, r, 3)
	r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
	clock.advance(73 * time.Hour)
	text := collectionTopic(t, kept.ctx, betaTopic)
	textBefore := collectionPresent(t, r, text).Sequence

	ctx, cancel := context.WithCancel(testnats.Context(t))
	run := make(chan error, 1)
	go func() { run <- passCollector(a).Run(ctx) }()
	testwait.Receive(t, "the pass to start while the hub check passes", started)
	refuseHub(t, a, &refuse)
	last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	published := len(a.pinnedSubjects(t))
	free()
	testwait.Receive(t, "the pass to end", ended)
	cancel()
	if err := testwait.Receive(t, "the collection run's end", run); err != nil {
		t.Fatal(err)
	}
	if writes := startWrites(a.pinnedSubjects(t)[published:]); len(writes) != 0 {
		t.Errorf("the pass published %v after the hub check came to refuse, want no write", writes)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != last {
		t.Errorf("the bucket's last sequence went from %d to %d during the pass whose hub check refused, want no store", last, after)
	}

	passHub(t, a, &refuse)
	collectionPass(t, passCollector(a))
	generation, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
	if err != nil {
		t.Fatal(err)
	}
	collectionPresent(t, r, generation)
	if h := r.writer.Head(unconfirmed.sid, unconfirmed.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair == nil {
		t.Errorf("the next pass left the unconfirmed registration's head %+v, want its confirmation", h)
	}
	if after := collectionPresent(t, r, text).Sequence; after <= textBefore {
		t.Errorf("the next pass left the needed text at %d, want it stored again after %d", after, textBefore)
	}
	headMarked(t, r, retired.ctx)
	headMarked(t, r, cid)
}

// fallbackRound is one round of the case's replicas' passes started together, with the case's clock
// held at their start, each replica's put on h.sync withheld at its pinned proxy until every pass
// holds one or has ended without one, and answers how many times each published h.sync there.
func (s *scaledCollection) fallbackRound() []int {
	t := s.t
	t.Helper()
	s.clock.hold()
	defer s.clock.release()
	starts := make([]int, len(s.replicas))
	held := make([]*testnats.Withheld, len(s.replicas))
	done := make([]chan error, len(s.replicas))
	for n, a := range s.replicas {
		starts[n] = len(a.pinnedSubjects(t))
		held[n] = a.pinned.Withhold(native.ContextSyncKeySubject, "")
		done[n] = make(chan error, 1)
	}
	for n := range s.replicas {
		go func() { done[n] <- s.measured(s.collectors[n].Pass) }()
	}
	ended := make([]bool, len(s.replicas))
	for n := range s.replicas {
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
	puts := make([]int, len(s.replicas))
	for n, a := range s.replicas {
		if !ended[n] {
			if err := testwait.Receive(t, "the pass's end", done[n]); err != nil {
				t.Fatal(err)
			}
		}
		puts[n] = countOf(a.pinnedSubjects(t)[starts[n]:], native.ContextSyncKeySubject)
	}
	s.noTimeout()
	return puts
}

// Two replicas start their passes together every 29.4 minutes, the case's shortest interval, in
// six rounds, with the source stopped (case 26o). The due contexts are creation heads that carry
// collect, written after the source stopped, so none is proved. Each round withholds each
// replica's put on h.sync until both are held, so both read the same h.sync revision. No other
// writer writes the bucket, so the rise of the bucket stream's last sequence counts the stored
// syncs, the first round's generation key aside: at most one in each two rounds, 0.98 hours, one
// in each round whose passes found h.sync older than the skip window of an hour plus S, and none
// where a pass found it younger, which waits for it. After the source resumes, the next passes
// prove and collect every due head.
func TestTwoReplicasStoreAtMostOneFallbackSyncInEachHour(t *testing.T) {
	runScaledCase(t, case26o)
}
func case26o(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	// Each replica's slot clock never moves, so neither takes or renews a rate slot key q.<i>, which
	// lives in the bucket: the bucket's writes are the passes' alone.
	slots := catchuptest.NewRunClock()
	s.start("a", 0, replicaConfig{slots: newSlotSeam(slots.Clock(1)).hooks()})
	s.start("b", 2, replicaConfig{slots: newSlotSeam(slots.Clock(1)).hooks()})
	pauseHeadSource(t, r, 1)
	defer resumeHeadSource(t, r, 1)
	var due []string
	for index := range 3 {
		cid := contextIDOf(t, rigSession, index)
		r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 1}}, 0)
		due = append(due, cid)
	}
	window := s.c.hour + s.c.skew
	last := func() uint64 { return r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq }
	hourStart, generationKey := last(), uint64(1)
	began := time.Now()
	perHour := int(time.Hour / s.c.shortest)
	for round := range 3 * perHour {
		s.at(began, float64(round)*s.c.shortest.Hours())
		sync, synced := collectionKey(t, r, native.ContextSyncKey)
		age := time.Since(sync.Time)
		younger := synced && age < window
		waits := []int64{collectorWaits(t, s.replicas[0]), collectorWaits(t, s.replicas[1])}
		roundStart, created := last(), uint64(0)
		if round == 0 {
			created = generationKey
		}
		puts := s.fallbackRound()
		if younger && puts[0]+puts[1] != 0 {
			t.Errorf("round %d: the passes that found h.sync %s old put %v syncs, want none", round, age, puts)
		}
		if stored := last() - roundStart - created; !younger && stored != 1 {
			t.Errorf("round %d: the passes that found h.sync %s old, past the skip window and S, %s, stored %d syncs, want one", round, age, window, stored)
		}
		for n, a := range s.replicas {
			got := collectorWaits(t, a) - waits[n]
			waitedAtMostTwice(t, a, fmt.Sprintf("round %d: replica %s's pass", round, a.name), waits[n])
			if younger && got != 1 {
				t.Errorf("round %d: replica %s's pass that found h.sync %s old counted %d landing waits under collector, want its one wait for that sync", round, a.name, age, got)
			}
		}
		if round%perHour == perHour-1 {
			if rise := last() - hourStart - generationKey; rise > 1 {
				t.Errorf("hour %d stored %d fallback syncs, want at most one", round/perHour, rise)
			}
			hourStart, generationKey = last(), 0
		}
	}
	resumeHeadSource(t, r, 1)
	testwait.Until(t, "the passes after the source resumed to collect every due head", func() ([]string, bool) {
		s.pass()
		var held []string
		for _, cid := range due {
			if h := r.writer.Head(rigSession, cid); !h.Marker {
				held = append(held, cid)
			}
		}
		return held, len(held) == 0
	})
	for _, cid := range due {
		s.headMarked(cid)
	}
}

// A pass creates the key g.<generation> of the bucket's current generation once, with an empty
// body, by a create at revision 0 with no Nats-Msg-Id; a pass of one context creates none; and
// later passes, with the clock past 72 hours, neither store it again nor delete it.
func TestAPassCreatesTheCurrentGenerationsKeyOnceAndNeverWritesOrCollectsIt(t *testing.T) {
	t.Run("a full bucket leaves the generation create to the next pass", func(t *testing.T) {
		r := newRig(t, rigConfig{store: limitedContextRecords})
		a := r.start("a", 0, replicaConfig{})
		key, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
		if err != nil {
			t.Fatal(err)
		}
		free := fillContextRecords(t, r)
		collector := passCollector(a)
		passCtx, cancelPass := context.WithTimeout(testnats.Context(t), 30*time.Second)
		err = collector.Pass(passCtx)
		ended := passCtx.Err()
		cancelPass()
		if ended != nil {
			t.Fatalf("the full pass waited for its generation create until its 30s bound: %v", err)
		}
		if msg, held := collectionKey(t, r, key); held {
			t.Fatalf("the full pass stored its generation key: %+v", msg)
		}
		free()
		collectionPass(t, collector)
		created := collectionPresent(t, r, key)
		if len(created.Data) != 0 || headerValueOf(created.Header, "Nats-Expected-Last-Subject-Sequence") != "0" || len(created.Header["Nats-Msg-Id"]) != 0 {
			t.Fatalf("generation create = %+v", created)
		}
		collectionPass(t, collector)
		if got := collectionPresent(t, r, key); got.Sequence != created.Sequence {
			t.Fatalf("generation stored again at %d after %d", got.Sequence, created.Sequence)
		}
	})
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

// A retired context's keys are not stored again under its retirement (case 26e): a pass an hour
// past the refresh age after the follow stores the followed text again before the retirement; then
// the texts and the authority part keep their revisions through the passes one, two and three hours
// past the refresh age after the retirement, the last an hour short of the delete age, and the whole
// context goes in the first pass after the retirement and the delete age.
func TestARetiredContextsKeysAreNotStoredAgainAndGoAfterRetirementPlus72Hours(t *testing.T) {
	runScaledCase(t, case26e)
}
func case26e(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.followed(betaTopic)
	followedText := collectionTopic(t, c.ctx, betaTopic)
	first := collectionPresent(t, r, followedText)
	s.at(first.Time, s.refreshHours()+1)
	s.pass()
	if again := collectionPresent(t, r, followedText); again.Sequence <= first.Sequence {
		t.Fatalf("the pass an hour past the refresh age after the follow left its text at %d, want it stored again", first.Sequence)
	}
	c.retired()
	retiredAt := recordStoredAt(t, r, c)
	authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{collectionTopic(t, c.ctx, alphaTopic), followedText, authority}
	stored := map[string]uint64{}
	for _, key := range keys {
		stored[key] = collectionPresent(t, r, key).Sequence
	}
	for _, hours := range []float64{s.refreshHours() + 1, s.refreshHours() + 2, s.deleteHours() - 1} {
		s.at(retiredAt, hours)
		s.pass()
		for _, key := range keys {
			if msg := collectionPresent(t, r, key); msg.Sequence != stored[key] {
				t.Errorf("the pass %v hours after the retirement stored %s again at %d, over %d", hours, key, msg.Sequence, stored[key])
			}
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired {
			t.Fatalf("the pass %v hours after the retirement left the head %+v, want the retirement", hours, h)
		}
	}
	s.at(retiredAt, s.deleteHours()+1)
	s.pass()
	for _, key := range keys {
		s.deleted(key)
	}
	s.headMarked(c.ctx)
}

// scaledCase is one case of (26) as its test declares it before it starts. Each case runs on a
// scale of its own, hour, the real time of one hour of its run, which covers ENVOY_NOTIFICATIONS's
// MaxAge and duplicates window, the collector's refresh and delete ages, the marker's Nats-TTL, the
// pass hour, the time between passes, the fallback sync's skip window, the age past which a change
// stores a text again, and each hour the case names. refresh and delete are the collector's refresh
// and delete ages in the case's hours; MaxAge, the duplicates window and the marker's Nats-TTL are
// delete. textRestore is the age past which a change stores a text again in the case's hours, zero
// for textRestoreAge's rule. landingWait, requestTimeout, attemptLimit and skew, the replicas'
// landing_wait, Hooks.RequestTimeout, T_a and S, keep real time. shortest is the shortest time from
// the start of a pass to the case's next event, the start of the next pass included, in the case's
// hours: one pass, its landing waits included, must take at most that time less its margin
// (passLimit), so it ends before that event changes what it reads. order, where set, refuses the
// case's own schedule of events at the case's ages and scale where it breaks R7's order
// (scaledOrderBreak).
type scaledCase struct {
	hour                        time.Duration
	landingWait, requestTimeout time.Duration
	attemptLimit, skew          time.Duration
	shortest                    time.Duration
	refresh, delete             time.Duration
	textRestore                 time.Duration
	order                       func(scaledCase) error
}

// of is d, a duration of the program or of the case, in the run's real time.
func (c scaledCase) of(d time.Duration) time.Duration {
	return time.Duration(float64(d) * float64(c.hour) / float64(time.Hour))
}

func (c scaledCase) textRestoreAge() time.Duration {
	if c.textRestore != 0 {
		return c.of(c.textRestore)
	}
	above, below := c.hour+c.skew, c.of(c.refresh)
	if third := c.of(c.delete) / 3; third > above && third < below {
		return third
	}
	return (above + below) / 2
}

func (c scaledCase) recordAttemptWait() time.Duration { return c.landingWait / 2 }

func (c scaledCase) requestTime() time.Duration { return scaledReadWaitBound + c.landingWait }

func (c scaledCase) drainLimit() time.Duration {
	return max(c.requestTime()+scaledDrainPast, time.Second)
}

const (
	scaledReadWaitBound = 62500 * time.Microsecond
	scaledDrainPast     = 15625 * time.Microsecond
	scaledAttemptLimit  = 1093750 * time.Microsecond
	scaledSkew          = 1125 * time.Millisecond
	heldClockSkew       = 2250 * time.Millisecond
)

func scaledOrderBreak(c scaledCase) error {
	order := []struct {
		name string
		d    time.Duration
	}{
		{"recordAttemptWait", c.recordAttemptWait()},
		{"landing_wait", c.landingWait},
		{"request_time", c.requestTime()},
		{"the drain limit", c.drainLimit()},
		{"T_a", c.attemptLimit},
		{"S", c.skew},
		{"the pass hour, the skip window and the time between passes", c.hour},
		{"the skip window with S", c.hour + c.skew},
		{"the age past which a change stores a text again", c.textRestoreAge()},
		{"the refresh age", c.of(c.refresh)},
		{"the delete age", c.of(c.delete)},
	}
	for n := 1; n < len(order); n++ {
		if order[n-1].d >= order[n].d {
			return fmt.Errorf("%s, %s, is not below %s, %s, as in production", order[n-1].name, order[n-1].d, order[n].name, order[n].d)
		}
	}
	if c.order != nil {
		return c.order(c)
	}
	return nil
}

// restoreSchedule is the schedule of (26n) in its case hours: firstRestore, how long before the
// retirement the stream is restored once; after the retirement, the passes at which the two parts
// are stored (parts), the pass before which the archive is taken (archive) and the second restore
// (restore); and firstPass, how long after the second restore's first sourced record the first
// pass after it comes, with one each case hour after that.
type restoreSchedule struct {
	firstRestore     float64
	parts            [2]float64
	archive, restore float64
	firstPass        float64
}

// case26nSchedule keeps (26n)'s events in R7's order at a refresh age of 2.5 hours and a delete age
// of 4, each edge half an hour or more from the passes on both sides: the refresh age between the
// parts' passes at 2 and 3 hours; the retirement's record leaving at 4, an hour after the second
// part's pass and half an hour before the archive's; the first part leaving at 6, a quarter of an
// hour before the second restore, and the second at 7, both before the first pass after it; and
// the restore's first sourced record leaving half an hour from the passes 3.5 and 4.5 hours after
// it. The first pass after the restore deletes both parts, which writes the head key 2.5 hours
// after that record, so that write is the delete age old only past the delete age and two hours:
// until then the head's going rests on that record alone.
var case26nSchedule = restoreSchedule{firstRestore: 1.5, parts: [2]float64{2, 3}, archive: 4.5, restore: 6.25, firstPass: 2.5}

// orderBreak refuses h at c's ages and scale unless its events come in R7's order, at R7's 10
// hours before the retirement and 24, 48, 71, 72, 96, 100 and 143 hours after it: the first restore
// and the first part each more than the skip window with S from the retirement, the archive between
// the retirement's record leaving and the first part leaving, so that its pass deletes no part, and
// both parts leaving before the first pass after the second restore; and unless every edge lies
// more than S from each pass. The passes after the second restore count from its first sourced
// record, which lands at the restore or later, so each comes at its hour here or later.
func (h restoreSchedule) orderBreak(c scaledCase) error {
	skew, refresh, deleteAge := float64(c.skew)/float64(c.hour), c.refresh.Hours(), c.delete.Hours()
	type event struct {
		name string
		at   float64
	}
	order := []event{
		{"first restore", -h.firstRestore},
		{"skip window with S before the retirement", -1 - skew},
		{"skip window with S after the retirement", 1 + skew},
		{"first part", h.parts[0]},
		{"refresh age", refresh},
		{"second part", h.parts[1]},
		{"retirement's record leaving", deleteAge},
		{"archive", h.archive},
		{"first part leaving", h.parts[0] + deleteAge},
		{"second restore", h.restore},
		{"second part leaving", h.parts[1] + deleteAge},
		{"first pass after the second restore", h.restore + h.firstPass},
	}
	for n := 1; n < len(order); n++ {
		if order[n-1].at >= order[n].at {
			return fmt.Errorf("(26n)'s %s, %.4g hours from the retirement, does not come before its %s, %.4g hours", order[n-1].name, order[n-1].at, order[n].name, order[n].at)
		}
	}
	passes := []float64{h.parts[0], h.parts[1], h.archive}
	for at := h.restore + h.firstPass; at <= h.restore+deleteAge+2; at++ {
		passes = append(passes, at)
	}
	edges := []event{
		{"refresh age", refresh},
		{"retirement's record leaving", deleteAge},
		{"first part leaving", h.parts[0] + deleteAge},
		{"second part leaving", h.parts[1] + deleteAge},
		{"second restore's first sourced record leaving", h.restore + deleteAge},
	}
	for _, edge := range edges {
		for _, pass := range passes {
			if d := pass - edge.at; d >= -skew && d <= skew {
				return fmt.Errorf("(26n)'s %s, %.4g hours from the retirement, lies within S, %.4g hours, of its pass at %.4g hours", edge.name, edge.at, skew, pass)
			}
		}
	}
	return nil
}

// Each scaled case keeps its request timeout at 137 ms in real time. The timeout permits a
// measured slowest request of at most 13.7 ms; a slower measurement requires a larger timeout.
// Both landing waits run at 1 s, the smallest whole second, or less in a case whose hours do not
// fit its shard at 1 s. The hour is the smallest multiple of 125 ms at which 1.05 * (passAllowance
// + 2 * landing_wait) = 1.05 * (330 ms + 2 * 1 s) = 2,446.5 ms fits the case's shortest interval:
// 2.5 s where that interval is an hour, and halfHourCase's 3 s where it is half an hour. The bounds
// that keep real time keep production's order beside landing_wait (scaledOrderBreak): each write's
// wait for its acknowledgement, half of landing_wait and above landingGrace's 200 ms; request_time,
// the stored read's wait bound of 62.5 ms beside landing_wait; the drain limit, 15.625 ms past it
// and at least the settings' 1 s; T_a, 1.09375 s, or above the longest hold of a collection record
// in a case that holds one; and S, 1.125 s, above the longest pass and below the hour, or 2.25 s in
// a case whose clock stands across a restore or held turns, above the longest such hold. The age
// past which a change stores a text again is a third of the delete age where that lies above the
// skip window with S and below the refresh age, as R7's 24 hours lie between 65 minutes and 48
// hours, and the middle of those two otherwise. The refresh and delete ages are the fewest of the
// case's hours that keep its schedule in R7's order and keep both above the skip window with S: 2
// and 4 hours where a row names no others. A deletion marker carries the delete age as its Nats-TTL
// header, and the marker check compares that header with the same age (markerTTL), so the check
// holds at a rerun's slower hour too, where the delete age need not be a whole number of seconds.
var scaledCases = map[string]scaledCase{
	"TestTheFallbackSyncProvesADueHeadAndThePassCollects":                     hourCase(2*time.Hour, 4*time.Hour),
	"TestTheNextPassDeletesAHeadLeftWithItsCollectionRecordPastTheScanCutoff": hourCase(2*time.Hour, 4*time.Hour),
	// (26c): the retirement 2 hours after the early text comes past the skip window with S and short
	// of the refresh age of 4 hours, as R7's 2 hours are short of 48, and the outage of 3.5 hours,
	// short of the refresh age as R7's 18 hours are, holds the passes half an hour and an hour and a
	// half past the retirement's delete age of 6 hours. The source resumes about half an hour after
	// the second of them starts.
	"TestProvedContextsLoseTheirKeysOnTimeThroughASourceOutageAndTheirHeadsAfterIt": halfHourCase(4*time.Hour, 6*time.Hour),
	// (26d): steps 15 minutes apart, so 2,446.5 ms fits a quarter of a 10 s hour and the three steps
	// take 45 minutes, inside one pass hour. The scan comes an hour past the delete age of 1.5 hours.
	"TestAContextWrittenEveryFewMinutesStillLosesItsDueText": scaledCaseAt(10*time.Second, 15*time.Minute, 75*time.Minute, 90*time.Minute),
	// (26e): the passes 49, 60 and 71 hours after the retirement come at the refresh age and one,
	// two and three hours, the last an hour short of the delete age.
	"TestARetiredContextsKeysAreNotStoredAgainAndGoAfterRetirementPlus72Hours": hourCase(2*time.Hour, 6*time.Hour),
	// (26f): the restore comes an hour past the refresh age of 3 hours, and the retirement after it
	// comes short of the delete age of 6 hours after the registration, as R7's 49 hours come short of
	// 72; the first pass of the retired head's schedule, 1.5 hours short of the delete age after the
	// retirement, comes more than an hour after the pass 1.5 hours past the delete age after the
	// registration.
	"TestARetirementAfterANotificationsRestoreIsNotCollectedEarly": hourCase(3*time.Hour, 6*time.Hour),
	// (26g): the follow 2 hours after the old text comes short of the refresh age of 2.5 hours, as
	// R7's 2 hours come short of 48.
	"TestAPassAfterANotificationsRestoreProvesLandingThroughTheSourcesConsumer": hourCase(150*time.Minute, 4*time.Hour),
	// (26h): the restore 2 hours into the retirement comes short of the refresh age of 2.5 hours, as
	// R7's 30 hours come short of 48.
	"TestARetiredHeadStaysUntil72HoursAfterANotificationsRestoreInItsLife": hourCase(150*time.Minute, 4*time.Hour),
	// (26i): passes half an hour apart, which 1.05 * (330 ms + 2 * 0.75 s) = 1,921.5 ms fits at
	// landing_wait 0.75 s and an hour of 4,166,666,667 ns, which makes the delete age of 2.4 hours
	// 10 s. The first pass starts half an hour before the creation record turns due. The other two
	// creation records, written 1.8 hours after the first, are written before the first pass, are not
	// due when the second pass, held an hour at its entry, scans 0.3 hours, above S, before they turn
	// due, and are due at the third, as at R7's ages. The refresh age of 1.5 hours stays above the
	// skip window with S.
	"TestAPassPastItsHourIsCountedOnceGoesOnToItsEndAndTheNextStartsWhenItEnds": func() scaledCase {
		c := scaledCaseAt(4166666667*time.Nanosecond, 30*time.Minute, 90*time.Minute, 144*time.Minute)
		c.landingWait = 750 * time.Millisecond
		return c
	}(),
	"TestAPartStoredUnderARetiredHeadKeepsTheHeadUntilItIsOlderThan72Hours": hourCase(2*time.Hour, 4*time.Hour),
	// (26k): the registration 2 hours after the old text comes short of the refresh age of 2.5
	// hours, as R7's 2 hours come short of 48. The first run holds its collection record across a
	// restore of about 2 s, so T_a of 2.5 s stands above that hold, S of 2.75 s above T_a and an
	// hour of 3 s above S.
	"TestACollectionStepAcrossAWriterHoldEndsWithItsPinnedConnection":                     heldRecordCase(150*time.Minute, 4*time.Hour),
	"TestACollectionStepAcrossAWriterHoldBetweenTheProofAndTheFourthStepLeavesTheContext": heldClockCase(150*time.Minute, 4*time.Hour),
	// (26l): the retirement, the restore and the part come on whole case hours: the restore 2 hours
	// into the retirement, past the skip window with S and short of the refresh age of 3 hours, as
	// R7's 30 hours are short of 48, and the part an hour short of the delete age of 5 hours, 12 s at
	// a 2.4 s hour. So the retirement's record, the copy of it that the restore sources and the part
	// turn older than the delete age at whole hours from the part, half an hour from the passes. The
	// 2 hours between the restore and the part, 4.8 s, hold the restore and two replicas' starts,
	// about 2.3 s; landing_wait at 0.75 s lets 1.05 * (330 ms + 2 * 0.75 s) = 1,921.5 ms fit the hour.
	"TestARestoreAndALatePartUnderARetiredHeadKeepTheHeadUntilThePartIsOlderThan72Hours": func() scaledCase {
		c := scaledCaseAt(2400*time.Millisecond, time.Hour, 3*time.Hour, 5*time.Hour)
		c.landingWait = 750 * time.Millisecond
		return c
	}(),
	"TestAKeyStoredYoungAtAReusedRevisionAfterARestoreIsNotDeleted":        heldClockCase(2*time.Hour, 4*time.Hour),
	"TestAKeyStoredYoungAtAReusedRevisionUnderTheSameIdentityIsNotDeleted": heldClockCase(2*time.Hour, 4*time.Hour),
	// (26n): the refresh age of 2.5 hours and the delete age of 4 keep its schedule (case26nSchedule)
	// in R7's order, which its own order check refuses to run without.
	"TestARetiredHeadWaitsForTheLatestRestoresFirstSourcedRecordToLeave": func() scaledCase {
		c := hourCase(150*time.Minute, 4*time.Hour)
		c.order = case26nSchedule.orderBreak
		return c
	}(),
	// (26o): rounds 29.4 minutes apart, 0.49 hours, so 1.05 * (330 ms + 2 * 1 s) = 2,446.5 ms fits
	// one of them at a 5 s hour, and the skip window with S, 1.225 hours, falls 0.245 hours, more
	// than S, from the second and third rounds after a sync; the refresh age of 3.5 hours outlasts
	// the rounds, as R7's 48 hours outlast 3.
	"TestTwoReplicasStoreAtMostOneFallbackSyncInEachHour": scaledCaseAt(5*time.Second, 1764*time.Second, 210*time.Minute, 4*time.Hour),
}

func scaledCaseAt(hour, shortest, refresh, delete time.Duration) scaledCase {
	return scaledCase{hour: hour, landingWait: time.Second, requestTimeout: 137 * time.Millisecond, attemptLimit: scaledAttemptLimit, skew: scaledSkew, shortest: shortest, refresh: refresh, delete: delete}
}

func hourCase(refresh, delete time.Duration) scaledCase {
	return scaledCaseAt(2500*time.Millisecond, time.Hour, refresh, delete)
}

func halfHourCase(refresh, delete time.Duration) scaledCase {
	c := scaledCaseAt(3*time.Second, 30*time.Minute, refresh, delete)
	c.landingWait = 540 * time.Millisecond
	return c
}

func heldClockCase(refresh, delete time.Duration) scaledCase {
	c := hourCase(refresh, delete)
	c.skew = heldClockSkew
	return c
}

func heldRecordCase(refresh, delete time.Duration) scaledCase {
	c := hourCase(refresh, delete)
	c.hour, c.attemptLimit, c.skew = 3*time.Second, 2500*time.Millisecond, 2750*time.Millisecond
	return c
}

// maxAgeIsTheDeleteAge refuses got, the configured MaxAge of ENVOY_NOTIFICATIONS, unless it is
// exactly c's delete age at c's scale.
func maxAgeIsTheDeleteAge(got time.Duration, c scaledCase) error {
	if want := c.of(c.delete); got != want {
		return fmt.Errorf("%s keeps its records %s, %.4g of the run's hours of %s, want the delete age, %.4g of them, %s", bus.Stream, got, float64(got)/float64(c.hour), c.hour, c.delete.Hours(), want)
	}
	return nil
}

const passAllowance = 330 * time.Millisecond

func passLimit(scale, shortest time.Duration) time.Duration {
	interval := time.Duration(float64(scale) * (float64(shortest) / float64(time.Hour)))
	return interval * 100 / 105
}

// requirePassFitsTheShortestInterval refuses a scale whose pass limit is shorter than
// passAllowance and both landing waits at landingWait. shortest is the case's shortest time from the
// start of a pass to its next event, the start of the next pass included, in the case's hours, and
// scale the real time of one hour of the run.
func requirePassFitsTheShortestInterval(scale, landingWait, shortest time.Duration) error {
	bound, limit := passAllowance+2*landingWait, passLimit(scale, shortest)
	if bound > limit {
		return fmt.Errorf("a pass of %s and two landing waits of %s, %s, does not fit the pass limit %s of the shortest interval %s at %s an hour", passAllowance, landingWait, bound, limit, shortest, scale)
	}
	return nil
}

// maxAgeIsTheDeleteAge accepts a MaxAge of exactly a case's delete age and refuses one an hour
// shorter or longer, R7's 71 and 73 hours, at the scale of each case of (26), so a case built with
// either fails before it starts.
func TestTheScaledMaxAgeRefusesAnHourLessOrMoreThanTheDeleteAge(t *testing.T) {
	for name, c := range scaledCases {
		if err := maxAgeIsTheDeleteAge(c.of(c.delete), c); err != nil {
			t.Errorf("%s: the delete age of %.4g hours of %s: %v", name, c.delete.Hours(), c.hour, err)
		}
		for _, off := range []time.Duration{-time.Hour, time.Hour} {
			if got := c.of(c.delete + off); maxAgeIsTheDeleteAge(got, c) == nil {
				t.Errorf("%s: %s at %s an hour was taken as the delete age of %.4g hours", name, got, c.hour, c.delete.Hours())
			}
		}
	}
}

// requirePassFitsTheShortestInterval takes a scale whose pass limit fits passAllowance and both
// landing waits and refuses one whose limit does not, and every case of (26) declares a scale that
// fits. With landing waits of 1 s, 1.05 * (330 ms + 2 s) is 2,446.5 ms: an hour of 2,446.5 ms has a
// pass limit of exactly 2,330 ms and fits, one a nanosecond shorter does not, and 15 minutes of an
// hour of 9,875 ms fit. With landing waits of 0.75 s, half of an hour of 3,843 ms fits and half of
// one a nanosecond shorter does not.
func TestTheScaleRefusesAPassThatOutlastsTheShortestInterval(t *testing.T) {
	const fits = 2446500 * time.Microsecond
	if err := requirePassFitsTheShortestInterval(fits, time.Second, time.Hour); err != nil {
		t.Errorf("an hour of %s, whose pass limit is the bound, was refused: %v", fits, err)
	}
	if err := requirePassFitsTheShortestInterval(fits-time.Nanosecond, time.Second, time.Hour); err == nil {
		t.Errorf("an hour of %s, whose pass limit is below the bound, was taken", fits-time.Nanosecond)
	}
	if err := requirePassFitsTheShortestInterval(9875*time.Millisecond, time.Second, 15*time.Minute); err != nil {
		t.Errorf("15 minutes of an hour of 9,875 ms were refused: %v", err)
	}
	if err := requirePassFitsTheShortestInterval(9750*time.Millisecond, time.Second, 15*time.Minute); err == nil {
		t.Error("15 minutes of an hour of 9,750 ms, whose pass limit is below the bound, were taken")
	}
	const halfFits = 3843 * time.Millisecond
	if err := requirePassFitsTheShortestInterval(halfFits, 750*time.Millisecond, 30*time.Minute); err != nil {
		t.Errorf("30 minutes of an hour of %s, whose pass limit is the bound, were refused: %v", halfFits, err)
	}
	if err := requirePassFitsTheShortestInterval(halfFits-time.Nanosecond, 750*time.Millisecond, 30*time.Minute); err == nil {
		t.Errorf("30 minutes of an hour of %s, whose pass limit is below the bound, were taken", halfFits-time.Nanosecond)
	}
	for name, c := range scaledCases {
		if err := requirePassFitsTheShortestInterval(c.hour, c.landingWait, c.shortest); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The schedule judge and nextRun: a wait 0.99 s after its deadline is on time and one 1 s after is
// off schedule, and so is a run in which a pass set a context aside or armed a hold; a collector's
// landing wait that timed out is late 1 s past its start plus landing_wait, and one that ended on
// its record 1 s past its start; a pass that takes exactly its pass limit is on time and one a
// nanosecond longer is off schedule, and so is a run in which a request the case does not hold
// reached the request timeout; the case's clock tells each hold's length at the next hold and at
// its release, and a hold a millisecond short of S fails nothing while one of S fails the run; a
// failure in an off-schedule run or in a rerun fails the case with no rerun; each rerun runs at 1.5
// times the real time per case hour of the run before it; three off-schedule runs fail the case
// with `timing`; where the deadline leaves less than 1.5 times the last run's time plus
// testwait.Margin(), no rerun starts and the case fails with `timing`, naming both numbers; and a
// 60-second deadline lets a run of 20 s rerun and fails one of 40 s with `timing`.
func TestTheScheduleJudgeTakesAWaitASecondLateAsOffScheduleAndKeepsItsForbiddenOutcomes(t *testing.T) {
	deadline := time.Now()
	onTime := &scheduleJudge{}
	onTime.wait("a wait", deadline, deadline.Add(990*time.Millisecond))
	if slip := onTime.offSchedule(); slip != "" {
		t.Errorf("a wait 0.99 s after its deadline put the run off schedule: %s", slip)
	}
	late := &scheduleJudge{}
	late.wait("a wait", deadline, deadline.Add(time.Second))
	if late.offSchedule() == "" {
		t.Error("a wait 1 s after its deadline left the run on schedule")
	}
	aside := &scheduleJudge{}
	aside.setAside(rigSession, "ctx")
	if aside.offSchedule() == "" {
		t.Error("a run whose pass set a context aside stayed on schedule")
	}
	armed := &scheduleJudge{}
	armed.armedHold("$KV." + native.ContextRecordsBucket + ".h.ses_held.ctx_held.hold")
	if armed.offSchedule() == "" {
		t.Error("a run whose pass armed a hold stayed on schedule")
	}
	const landingWait = 250 * time.Millisecond
	for _, wait := range []struct {
		what     string
		took     time.Duration
		timedOut bool
		late     bool
	}{
		{"a wait that timed out 0.99 s past landing_wait", landingWait + 990*time.Millisecond, true, false},
		{"a wait that timed out 1 s past landing_wait", landingWait + time.Second, true, true},
		{"a wait that ended on its record 0.99 s after its start", 990 * time.Millisecond, false, false},
		{"a wait that ended on its record 1 s after its start", time.Second, false, true},
	} {
		judge := &scheduleJudge{}
		judge.collectorWait(5, landingWait, deadline, deadline.Add(wait.took), landingWait, wait.timedOut)
		if late := judge.offSchedule() != ""; late != wait.late {
			t.Errorf("%s put the run off schedule %t, want %t", wait.what, late, wait.late)
		}
	}
	limited := &scaledCollection{t: t, c: scaledCase{hour: 2100 * time.Millisecond, shortest: time.Hour}, judge: &scheduleJudge{}}
	limited.record(2*time.Second, 0)
	if slip := limited.judge.offSchedule(); slip != "" {
		t.Errorf("a pass of 2 s, exactly the pass limit of an hour of 2.1 s, put the run off schedule: %s", slip)
	}
	limited.record(2*time.Second+time.Nanosecond, 0)
	if limited.judge.offSchedule() == "" {
		t.Error("a pass a nanosecond past the pass limit of an hour of 2.1 s left the run on schedule")
	}
	unplanted := &scaledCollection{t: t, c: scaledCase{hour: 2500 * time.Millisecond, requestTimeout: 137 * time.Millisecond}, judge: &scheduleJudge{}, began: time.Now()}
	unplanted.requestEnded(context.Background(), 137*time.Millisecond, true)
	unplanted.report()
	if unplanted.judge.offSchedule() == "" {
		t.Error("a run in which a request the case does not hold reached the request timeout stayed on schedule")
	}
	var spans []time.Duration
	clock := &passClock{ended: func(span time.Duration) { spans = append(spans, span) }}
	clock.hold()
	clock.hold()
	clock.release()
	clock.release()
	if len(spans) != 2 {
		t.Errorf("two holds of the case's clock, the second ended by its release, told the spans %v, want two", spans)
	}
	held := &scaledCollection{t: t, c: scaledCase{skew: time.Second}}
	held.clockHeld(time.Second - time.Millisecond)
	if len(held.reachedS) != 0 {
		t.Errorf("a hold of the case's clock a millisecond short of S, %s, failed the run: %v", held.c.skew, held.reachedS)
	}
	held.clockHeld(time.Second)
	if len(held.reachedS) != 1 {
		t.Errorf("a hold of the case's clock of S, %s, did not fail the run: %v", held.c.skew, held.reachedS)
	}

	const hour, took = 10 * time.Second, 100 * time.Second
	off := scheduledRun{hour: hour, took: took, slip: "a wait returned 1s after its deadline"}
	judged := func(what string, runs []scheduledRun, left time.Duration, bounded bool) (time.Duration, bool, error) {
		t.Helper()
		next, done, err := nextRun(runs, left, bounded)
		t.Logf("%s: next %s, done %t, %v", what, next, done, err)
		return next, done, err
	}
	if _, done, err := judged("a run on schedule", []scheduledRun{{hour: hour, took: took}}, time.Hour, true); !done || err != nil {
		t.Errorf("a run that kept its schedule did not decide the case: done %t, %v", done, err)
	}
	failedOff := off
	failedOff.failed = true
	if _, done, err := judged("a failed off-schedule run", []scheduledRun{failedOff}, time.Hour, true); !done || err != nil {
		t.Errorf("a failure in an off-schedule run did not fail the case at once: done %t, %v", done, err)
	}
	failedRerun := scheduledRun{hour: 15 * time.Second, took: 150 * time.Second, failed: true, slip: off.slip}
	if _, done, err := judged("a failed rerun", []scheduledRun{off, failedRerun}, time.Hour, true); !done || err != nil {
		t.Errorf("a failure in a rerun did not fail the case at once: done %t, %v", done, err)
	}
	if next, done, err := judged("one off-schedule run", []scheduledRun{off}, time.Hour, true); done || err != nil || next != 15*time.Second {
		t.Errorf("after one off-schedule run of 10 s a case hour the case ran again at %s (done %t, %v), want 15s", next, done, err)
	}
	second := scheduledRun{hour: 15 * time.Second, took: 150 * time.Second, slip: off.slip}
	if next, done, err := judged("two off-schedule runs", []scheduledRun{off, second}, time.Hour, true); done || err != nil || next != 22500*time.Millisecond {
		t.Errorf("after a second off-schedule run at 15 s a case hour the case ran again at %s (done %t, %v), want 22.5s", next, done, err)
	}
	third := scheduledRun{hour: 22500 * time.Millisecond, took: 225 * time.Second, slip: off.slip}
	if _, done, err := judged("three off-schedule runs", []scheduledRun{off, second, third}, time.Hour, true); done || err == nil || !strings.Contains(err.Error(), "timing") || !strings.Contains(err.Error(), "measured 3m45s") {
		t.Errorf("three off-schedule runs did not fail the case with timing and each run's time: done %t, %v", done, err)
	}
	margin := testwait.Margin()
	fits := 150*time.Second + margin
	if _, _, err := judged("a deadline that just fits", []scheduledRun{off}, fits, true); err != nil {
		t.Errorf("a deadline leaving 150 s and the margin %s did not let the rerun start: %v", margin, err)
	}
	short := fits - time.Millisecond
	if _, done, err := judged("a deadline that does not fit", []scheduledRun{off}, short, true); done || err == nil || !strings.Contains(err.Error(), "timing") || !strings.Contains(err.Error(), "would need 150 s") || !strings.Contains(err.Error(), fmt.Sprintf("leaves %.0f s", short.Seconds())) {
		t.Errorf("a deadline leaving less than 150 s and the margin %s did not fail the case with timing naming both: done %t, %v", margin, done, err)
	}
	if next, done, err := judged("a 60-second deadline after a run of 20 s", []scheduledRun{{hour: 2500 * time.Millisecond, took: 20 * time.Second, slip: off.slip}}, time.Minute, true); done || err != nil || next != 3750*time.Millisecond {
		t.Errorf("a deadline of 60 s, which leaves 30 s for the rerun beside the margin %s, ran it at %s (done %t, %v), want 3.75s", margin, next, done, err)
	}
	if _, done, err := judged("a 60-second deadline after a run of 40 s", []scheduledRun{{hour: 2500 * time.Millisecond, took: 40 * time.Second, slip: off.slip}}, time.Minute, true); done || err == nil || !strings.Contains(err.Error(), "timing") {
		t.Errorf("a deadline of 60 s, which leaves less than 60 s for the rerun beside the margin %s, let it start: done %t, %v", margin, done, err)
	}
	if _, _, err := judged("no deadline", []scheduledRun{off}, 0, false); err != nil {
		t.Errorf("a test with no deadline did not let the rerun start: %v", err)
	}
}

// A scaled case takes a request that reached the request timeout as the fault it plants only when
// that request is the one the case holds: its operation on its subject, sent under the step that
// holds it and in flight from before the hold's release. A timeout under that step with no such
// call in flight, of another subject or of a store of the held subject while the held read is in
// flight, of a read of the held subject sent after the release, and a timeout outside the step,
// each put the run off its schedule.
func TestAScaledCaseTakesOnlyItsHeldRequestsTimeoutAsPlanted(t *testing.T) {
	const timeout = 137 * time.Millisecond
	s := &scaledCollection{c: scaledCase{requestTimeout: timeout}}
	subject := "$KV." + native.ContextRecordsBucket + ".h.ses_held.ctx_held"
	read := bus.TimedRequest{Op: bus.TimedRead, Subject: subject}
	held := &heldRequest{op: bus.TimedRead, subject: subject}
	step := held.step(context.Background())
	s.ended(step, read, timeout, true)
	ended := held.call(bus.TimedRead, subject)
	s.ended(step, bus.TimedRequest{Op: bus.TimedRead, Subject: "$KV." + native.ContextRecordsBucket + ".h.ses_held.ctx_other"}, timeout, true)
	s.ended(step, bus.TimedRequest{Op: bus.TimedStore, Subject: subject}, timeout, true)
	s.ended(context.Background(), read, timeout, true)
	s.ended(step, read, timeout, true)
	ended()
	held.release()
	late := held.call(bus.TimedRead, subject)
	s.ended(step, read, timeout, true)
	late()
	if len(s.planted) != 1 || len(s.timedOut) != 5 {
		t.Fatalf("the case took %v as planted and %v as failing, want the held request's one timeout planted and the other five failing", s.planted, s.timedOut)
	}
}

// requireDeleteAgeMaxAge fails t unless ENVOY_NOTIFICATIONS's configured MaxAge, read from
// STREAM.INFO, is c's delete age at c's scale.
func requireDeleteAgeMaxAge(t *testing.T, r *rig, c scaledCase) {
	t.Helper()
	if err := maxAgeIsTheDeleteAge(r.streamInfo(bus.Stream).Config.MaxAge, c); err != nil {
		t.Fatal(err)
	}
}

// scaledCollection is the collection of a case of (26): the case, its replicas and their
// collections at the case's ages in its hours, on one passClock that holds every replica's time at
// each pass's start, each, where set, run before each pass, oneAtATime, which runs the replicas' passes
// of one instant in turn, since two passes that find one head due at once write its collection record
// at one revision and the refused one arms a hold, what the case's requests, passes and clock holds
// took, when the case reported them, and the judge of the run's schedule.
type scaledCollection struct {
	t          *testing.T
	r          *rig
	c          scaledCase
	clock      *passClock
	replicas   []*replica
	collectors []*catchup.CollectorForTest
	each       func()
	oneAtATime bool
	began      time.Time
	reported   time.Time
	judge      *scheduleJudge
	rules      waitRecorder

	mu         sync.Mutex
	slowest    time.Duration
	timedOut   []string
	planted    []string
	waits      []string
	longest    time.Duration
	most       int64
	clockHolds []time.Duration
	reachedS   []time.Duration
}

// scaledPassRequests marks the context of one pass, under which requestEnded counts the pass's
// requests.
type scaledPassRequests struct{}

// newScaledCollectionRig is the rig of one run of the case of (26) that t runs (scaledCases,
// runScaledCase) at scale, the run's real time of one case hour, whose ENVOY_NOTIFICATIONS keeps its
// records, and its message ids, for the case's delete age, and the case's collection, which has no
// replica yet. Before the case starts it fails t when one of the case's passes at its worst does not
// fit the case's shortest interval, when the case's durations break production's order, or when
// the stream's configured MaxAge, read back, is not that delete age.
func newScaledCollectionRig(t *testing.T, scale time.Duration) (*rig, *scaledCollection) {
	t.Helper()
	name, _, _ := strings.Cut(t.Name(), "/")
	c, declared := scaledCases[name]
	if !declared {
		t.Fatalf("%s is no case of scaledCases", name)
	}
	judge, running := runningCases.Load(name)
	if !running {
		t.Fatalf("%s runs outside runScaledCase, which judges its schedule", name)
	}
	c.hour = scale
	if err := requirePassFitsTheShortestInterval(c.hour, c.landingWait, c.shortest); err != nil {
		t.Fatal(err)
	}
	if err := scaledOrderBreak(c); err != nil {
		t.Fatal(err)
	}
	var s *scaledCollection
	t.Cleanup(func() {
		if s != nil {
			t.Logf("the rig's replicas and servers stopped %s after the case's report", time.Since(s.reported).Round(time.Millisecond))
		}
	})
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Stream != nil && store.Stream.Name == bus.Stream {
			store.Stream.MaxAge, store.Stream.Duplicates = c.of(c.delete), c.of(c.delete)
		}
	}})
	requireDeleteAgeMaxAge(t, r, c)
	s = &scaledCollection{t: t, r: r, c: c, clock: &passClock{}, began: time.Now(), judge: judge.(*scheduleJudge)}
	s.clock.ended = s.clockHeld
	t.Cleanup(s.report)
	return r, s
}

// start starts the replica name at member on the case's clock, S, landing_wait, request timeout and
// the bounds that keep real time, with config's own hooks, configuration, logger and environment
// beside them, and its collection at the case's ages.
func (s *scaledCollection) start(name string, member int, config replicaConfig) *replica {
	s.t.Helper()
	skew := s.c.skew
	config.now = s.clock.now
	config.hooks.ClockSkew = &skew
	config.hooks.RequestTimeout, config.hooks.RequestEnded = s.c.requestTimeout, s.requestEnded
	config.hooks.CollectorWait = s.collectorWait
	config.hooks.ContextSetAside = func(_ context.Context, sid, cid string) { s.judge.setAside(sid, cid) }
	conditional := config.hooks.ConditionalWrite
	config.hooks.ConditionalWrite = func(ctx context.Context, kind, subject string, expected uint64) error {
		if kind == "hold-first" {
			s.judge.armedHold(subject)
		}
		if conditional == nil {
			return nil
		}
		return conditional(ctx, kind, subject, expected)
	}
	s.rules.watch(name, &config.hooks)
	configure := config.configure
	config.configure = func(c *catchup.Config) {
		c.Settings.RequestTime, c.Settings.DrainLimit = s.c.requestTime(), s.c.drainLimit()
		catchup.SetStoredReadWaitBound(c, scaledReadWaitBound)
		catchup.SetDrainPastRequestTime(c, scaledDrainPast)
		catchup.SetCollectionAttemptTimes(c, s.c.attemptLimit, 0, 0)
		catchup.SetRecordAttemptWait(c, s.c.recordAttemptWait())
		catchup.SetTextRestoreAge(c, s.c.textRestoreAge())
		if configure != nil {
			configure(c)
		}
	}
	config.env = append([]string{catchup.LandingWaitSetting + "=" + s.c.landingWait.String()}, config.env...)
	a := s.r.start(name, member%len(s.r.cluster.Servers), config)
	s.replicas = append(s.replicas, a)
	s.collectors = append(s.collectors, catchup.NewCollectorForTest(a.service, s.ages()))
	return a
}

// startPair starts the replicas name, at member, and name+"-second", at the next member.
func (s *scaledCollection) startPair(name string, member int) {
	s.t.Helper()
	s.start(name, member, replicaConfig{})
	s.start(name+"-second", member+1, replicaConfig{})
}

// ages are the case's ages in its hours, beside a pass hour, a skip window and a time between the
// starts of two passes of one of them, as R7's are.
func (s *scaledCollection) ages() catchup.CollectionAges {
	return catchup.CollectionAges{
		Refresh: s.c.of(s.c.refresh), Delete: s.c.of(s.c.delete), Every: s.c.hour, MarkerTTL: s.markerTTL(),
		SkipWindow: s.c.hour, PassHour: s.c.hour,
	}
}

// markerTTL is the Nats-TTL of a deletion marker: the case's delete age.
func (s *scaledCollection) markerTTL() string { return s.c.of(s.c.delete).String() }

func (s *scaledCollection) refreshHours() float64 { return s.c.refresh.Hours() }

func (s *scaledCollection) deleteHours() float64 { return s.c.delete.Hours() }

// collector is replica a's collection.
func (s *scaledCollection) collector(a *replica) *catchup.CollectorForTest {
	s.t.Helper()
	i := slices.Index(s.replicas, a)
	if i < 0 {
		s.t.Fatalf("replica %s is not one of the case's", a.name)
	}
	return s.collectors[i]
}

// requestEnded is each replica's Hooks.RequestEnded: ended, for the request its context names
// (bus.TimedRequestOf).
func (s *scaledCollection) requestEnded(ctx context.Context, took time.Duration, timedOut bool) {
	request, _ := bus.TimedRequestOf(ctx)
	s.ended(ctx, request, took, timedOut)
}

// ended counts request under its pass's context, keeps the slowest, and keeps each that reached
// the case's request timeout: as planted where it is the request the step under ctx holds, and as
// failing otherwise.
func (s *scaledCollection) ended(ctx context.Context, request bus.TimedRequest, took time.Duration, timedOut bool) {
	if requests, ok := ctx.Value(scaledPassRequests{}).(*atomic.Int64); ok {
		requests.Add(1)
	}
	held, holding := ctx.Value(heldStep{}).(*heldRequest)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slowest = max(s.slowest, took)
	switch {
	case timedOut && holding && held.holding(request, took, s.c.requestTimeout):
		s.planted = append(s.planted, held.op+" of "+held.subject+" after "+took.String())
	case timedOut:
		s.timedOut = append(s.timedOut, request.Op+" of "+request.Subject+" after "+took.String())
	}
}

type heldStep struct{}

// heldRequest is the request a step of a case holds, its operation op (bus.TimedRead, TimedStore
// or TimedInfo) on subject: the calls of it in flight that were sent before the hold's release,
// the proxy hold where the case holds it there, and when the case released it.
type heldRequest struct {
	op, subject string
	inFlight    atomic.Int64
	proxy       atomic.Pointer[testnats.Withheld]
	released    atomic.Int64
}

// holds is the request of operation op on subject that a step of a's holds, whose calls on a's
// pinned connection it counts.
func (s *scaledCollection) holds(a *replica, op, subject string) *heldRequest {
	s.t.Helper()
	pinned, err := catchup.PinnedForTest(a.service)
	if err != nil {
		s.t.Fatalf("replica %s holds no pinned connection: %v", a.name, err)
	}
	held := &heldRequest{op: op, subject: subject}
	restoreStores := pinned.AnswerStoresForTest(func(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		defer held.call(bus.TimedStore, write.Subject)()
		return stream()
	})
	restoreReads := pinned.AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		defer held.call(bus.TimedRead, read.Subject)()
		return leader()
	})
	s.t.Cleanup(func() {
		restoreReads()
		restoreStores()
	})
	return held
}

// call counts a call of op on subject in flight until the function it returns, where it is the held
// request sent before the hold's release.
func (h *heldRequest) call(op, subject string) (ended func()) {
	if op != h.op || subject != h.subject || h.released.Load() != 0 {
		return func() {}
	}
	h.inFlight.Add(1)
	return func() { h.inFlight.Add(-1) }
}

func (h *heldRequest) at(w *testnats.Withheld) { h.proxy.Store(w) }

// release ends the hold: it marks when, and releases the proxy hold where there is one.
func (h *heldRequest) release() {
	h.released.CompareAndSwap(0, time.Now().UnixNano())
	if w := h.proxy.Load(); w != nil {
		w.Release()
	}
}

// holding reports whether request, which reached timeout after took, is the held request: its
// operation on its subject, with a call of it in flight from before the release, or held at the
// proxy from before its end until the release.
func (h *heldRequest) holding(request bus.TimedRequest, took, timeout time.Duration) bool {
	if request.Op != h.op || request.Subject != h.subject {
		return false
	}
	if h.inFlight.Load() > 0 {
		return true
	}
	w := h.proxy.Load()
	if w == nil {
		return false
	}
	select {
	case <-w.Held():
	default:
		return false
	}
	released := h.released.Load()
	return released == 0 || released >= time.Now().Add(timeout-took).UnixNano()
}

func (h *heldRequest) step(ctx context.Context) context.Context {
	return context.WithValue(ctx, heldStep{}, h)
}

func (s *scaledCollection) collectorWait(_ context.Context, step int, armed time.Duration) func(timedOut bool) {
	began := time.Now()
	return func(timedOut bool) {
		returned := time.Now()
		s.judge.collectorWait(step, armed, began, returned, s.c.landingWait, timedOut)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.waits = append(s.waits, fmt.Sprintf("step %d armed %s took %s timed out %t", step, armed, returned.Sub(began).Round(time.Millisecond), timedOut))
	}
}

// noTimeout ends the run, which decides nothing, when a request the case does not hold reached the
// case's request timeout: the runner was then slower than the timeout allows, and the case's order
// of events is no longer the one its scale was chosen for.
func (s *scaledCollection) noTimeout() {
	s.t.Helper()
	s.mu.Lock()
	timedOut := slices.Clone(s.timedOut)
	s.mu.Unlock()
	if len(timedOut) > 0 {
		s.t.Skipf("%d requests the case does not hold reached the case's request timeout %s, after %v: the runner was slower than the timeout allows", len(timedOut), s.c.requestTimeout, timedOut)
	}
}

// measured runs run, one pass or one step of a pass, under a context that counts its requests, and
// keeps how long it took and how many requests it sent (record).
func (s *scaledCollection) measured(run func(ctx context.Context) error) error {
	var requests atomic.Int64
	ctx := context.WithValue(testnats.Context(s.t), scaledPassRequests{}, &requests)
	began := time.Now()
	err := run(ctx)
	s.record(time.Since(began), requests.Load())
	return err
}

// record keeps one pass's time and count of requests where either is the case's largest so far, and
// puts the run off its schedule when the pass took longer than the case's pass limit at its scale.
func (s *scaledCollection) record(took time.Duration, requests int64) {
	if limit := passLimit(s.c.hour, s.c.shortest); took > limit {
		s.judge.slip(fmt.Sprintf("a pass took %s, past the pass limit %s", took, limit))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.longest, s.most = max(s.longest, took), max(s.most, requests)
}

func (s *scaledCollection) clockHeld(span time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clockHolds = append(s.clockHolds, span.Round(time.Millisecond))
	if span >= s.c.skew {
		s.reachedS = append(s.reachedS, span)
	}
}

// report logs what the case measured, puts the run off its schedule when a request the case does
// not hold reached its timeout, and fails it for each way a pass broke R7's rules on its landing
// waits (waitRecorder.judge) and when a hold of the case's clock reached S: the replicas' clock then
// stood more than S behind the servers'.
func (s *scaledCollection) report() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reported = time.Now()
	if len(s.timedOut) > 0 {
		s.judge.slip(fmt.Sprintf("%d requests the case does not hold reached the case's request timeout %s, after %v", len(s.timedOut), s.c.requestTimeout, s.timedOut))
	}
	if len(s.reachedS) > 0 {
		s.t.Errorf("the case's clock was held %v, each at or past S, %s", s.reachedS, s.c.skew)
	}
	s.rules.judge(s.t, s.c.landingWait)
	s.t.Logf("scaled case at %s an hour, pass limit %s, request timeout %s, landing_wait %s, S %s: ran %s; longest pass %s; most requests in one pass %d; slowest request %s; %d requests reached the timeout, and the held one %v; collector waits %v; clock holds %v, longest %s; %s",
		s.c.hour, passLimit(s.c.hour, s.c.shortest), s.c.requestTimeout, s.c.landingWait, s.c.skew, time.Since(s.began).Round(time.Millisecond), s.longest.Round(time.Millisecond), s.most, s.slowest.Round(time.Microsecond), len(s.timedOut), s.planted, s.waits, s.clockHolds, slices.Max(append([]time.Duration{0}, s.clockHolds...)), s.judge.verdict())
}

// pass runs each, then a collection pass of each of replicas, every replica of the case where
// replicas names none, all at once with the case's clock held at their start, each of which waits
// at most twice, and answers that time.
func (s *scaledCollection) pass(replicas ...*replica) time.Time {
	s.t.Helper()
	if len(replicas) == 0 {
		replicas = slices.Clone(s.replicas)
	}
	if s.each != nil {
		s.each()
	}
	at := s.clock.hold()
	defer s.clock.release()
	before := make([]int64, len(replicas))
	done := make([]chan error, len(replicas))
	ended := func(i int, a *replica) {
		if err := testwait.Receive(s.t, "replica "+a.name+"'s pass", done[i]); err != nil {
			s.t.Fatal(err)
		}
		waitedAtMostTwice(s.t, a, "replica "+a.name+"'s pass at "+at.Format(time.StampMilli), before[i])
	}
	for i, a := range replicas {
		before[i] = collectorWaits(s.t, a)
		collector := s.collector(a)
		done[i] = make(chan error, 1)
		go func() { done[i] <- s.measured(collector.Pass) }()
		if s.oneAtATime {
			ended(i, a)
		}
	}
	if !s.oneAtATime {
		for i, a := range replicas {
			ended(i, a)
		}
	}
	s.noTimeout()
	return at
}

// steps runs run, the steps of a pass of replica a's collection, with the case's clock held at their
// start, and fails t when run fails.
func (s *scaledCollection) steps(a *replica, run func(ctx context.Context, collector *catchup.CollectorForTest) error) {
	s.t.Helper()
	collector := s.collector(a)
	s.clock.hold()
	defer s.clock.release()
	if err := s.measured(func(ctx context.Context) error { return run(ctx, collector) }); err != nil {
		s.t.Fatal(err)
	}
	s.noTimeout()
}

// stop stops every replica of the case, which then holds none.
func (s *scaledCollection) stop() {
	s.t.Helper()
	for _, a := range s.replicas {
		stopReplica(s.t, a)
	}
	s.replicas, s.collectors = nil, nil
}

// at waits until the wall clock reaches hours of the case's hours after from, and tells the judge
// when the wait returned.
func (s *scaledCollection) at(from time.Time, hours float64) {
	s.t.Helper()
	target := from.Add(time.Duration(hours * float64(s.c.hour)))
	what := fmt.Sprintf("%v of the case's hours after %s", hours, from.Format(time.StampMilli))
	testwait.Until(s.t, what, func() (bool, bool) {
		due := !time.Now().Before(target)
		return due, due
	})
	s.judge.wait("the wait for "+what, target, time.Now())
}

// scheduleSlip is how late after its right deadline a wait of a run may return and still count as
// on time.
const scheduleSlip = time.Second

// slowerRunFactor is the real time per case hour of a slower rerun, and its expected real time, as a
// multiple of the run before it; slowerReruns is the most slower reruns a case runs.
const (
	slowerRunFactor = 1.5
	slowerReruns    = 2
)

// scheduleJudge reads one run of a case of (26) for what puts it off its schedule: a wait that
// returned scheduleSlip or more after its right deadline, a context that a pass set aside, whose
// second read keeps 150 real seconds, a hold that a pass armed, whose TTL, renewal and bound keep
// R7's real time, a pass that took longer than the case's pass limit (passLimit), or a request that
// the case does not hold reaching the request timeout. A run off its schedule can never pass its
// case.
type scheduleJudge struct {
	mu    sync.Mutex
	slips []string
}

// wait judges a wait of the run that returned at returned and whose right deadline is deadline.
func (j *scheduleJudge) wait(what string, deadline, returned time.Time) {
	if late := returned.Sub(deadline); late >= scheduleSlip {
		j.slip(fmt.Sprintf("%s returned %s after its deadline", what, late.Round(time.Millisecond)))
	}
}

func (j *scheduleJudge) collectorWait(step int, armed time.Duration, began, returned time.Time, landingWait time.Duration, timedOut bool) {
	deadline := began
	if timedOut {
		deadline = began.Add(landingWait)
	}
	j.wait(fmt.Sprintf("the collector's landing wait at step %d armed for %s (timed out %t)", step, armed, timedOut), deadline, returned)
}

// setAside judges a pass that set the context cid of session sid aside.
func (j *scheduleJudge) setAside(sid, cid string) {
	j.slip(fmt.Sprintf("a pass set context %s.%s aside", sid, cid))
}

func (j *scheduleJudge) armedHold(subject string) {
	j.slip(fmt.Sprintf("a pass armed a hold on %s", subject))
}

func (j *scheduleJudge) slip(cause string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.slips = append(j.slips, cause)
}

// offSchedule is why the run is off its schedule, empty while it keeps it.
func (j *scheduleJudge) offSchedule() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return strings.Join(j.slips, "; ")
}

// verdict says whether the run kept its schedule.
func (j *scheduleJudge) verdict() string {
	if slip := j.offSchedule(); slip != "" {
		return "off schedule: " + slip
	}
	return "on schedule"
}

// scheduledRun is one run of a case of (26): its real time per case hour, its measured real time,
// why it was off its schedule (empty when it kept it), and whether it failed, which is an outcome
// the case forbids.
type scheduledRun struct {
	hour   time.Duration
	took   time.Duration
	slip   string
	failed bool
}

func (r scheduledRun) String() string {
	return fmt.Sprintf("the run at %s a case hour, measured %s, off schedule: %s", r.hour, r.took.Round(time.Second), r.slip)
}

// nextRun judges a case's runs so far, as Verification's catchup-v-records asks. A run that failed
// fails the case, off its schedule or not, and a run that kept its schedule decides the case: either
// way done. A run off its schedule that failed nothing decides nothing: the answer is a slower
// rerun's real time per case hour, slowerRunFactor times the last run's, where fewer than
// slowerReruns reruns ran and slowerRunFactor times the last run's measured time fits in left, what
// the test binary's deadline leaves (none where unbounded), less testwait.Margin(). Otherwise the
// case fails with the cause `timing`, naming each run's cause and measured time, and where the rerun
// does not fit, the seconds it would need and the seconds left.
func nextRun(runs []scheduledRun, left time.Duration, bounded bool) (hour time.Duration, done bool, err error) {
	last := runs[len(runs)-1]
	if last.failed || last.slip == "" {
		return 0, true, nil
	}
	if len(runs) > slowerReruns {
		return 0, false, fmt.Errorf("timing: no run of the case kept its schedule: %v", runs)
	}
	need, margin := time.Duration(slowerRunFactor*float64(last.took)), testwait.Margin()
	if bounded && need > left-margin {
		return 0, false, fmt.Errorf("timing: %v; a slower rerun would need %.0f s, and the deadline leaves %.0f s less %.1f s", runs, need.Seconds(), left.Seconds(), margin.Seconds())
	}
	return time.Duration(slowerRunFactor * float64(last.hour)), false, nil
}

// runningCases holds, by test name, the schedule judge of the run that runScaledCase runs now.
var runningCases sync.Map

// runScaledCase runs run, the case of (26) that t names, at the case's scale in a subtest of its
// own, and again more slowly while nextRun asks, each run with a schedule judge of its own that
// newScaledCollectionRig hands to the run's collection; it fails t where nextRun answers `timing`.
func runScaledCase(t *testing.T, run func(t *testing.T, scale time.Duration)) {
	t.Helper()
	c, declared := scaledCases[t.Name()]
	if !declared {
		t.Fatalf("%s is no case of scaledCases", t.Name())
	}
	var runs []scheduledRun
	for scale := c.hour; ; {
		judge := &scheduleJudge{}
		runningCases.Store(t.Name(), judge)
		began := time.Now()
		passed := t.Run(fmt.Sprintf("at %s a case hour", scale), func(t *testing.T) { run(t, scale) })
		runs = append(runs, scheduledRun{hour: scale, took: time.Since(began), slip: judge.offSchedule(), failed: !passed})
		runningCases.Delete(t.Name())
		deadline, bounded := t.Deadline()
		next, done, err := nextRun(runs, time.Until(deadline), bounded)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			return
		}
		t.Logf("%v, decides nothing: the case runs again at %s a case hour", runs[len(runs)-1], next)
		scale = next
	}
}

// since is how many of the case's hours at is after from.
func (s *scaledCollection) since(from, at time.Time) float64 {
	return float64(at.Sub(from)) / float64(s.c.hour)
}

// deleted fails t unless key holds the case's deletion marker.
func (s *scaledCollection) deleted(key string) bus.SubjectMessage {
	s.t.Helper()
	return collectionDeleted(s.t, s.r, key, s.markerTTL())
}

// headMarked fails t unless the head key of context cid of rigSession holds the case's deletion
// marker.
func (s *scaledCollection) headMarked(cid string) bus.SubjectMessage {
	s.t.Helper()
	key, err := native.ContextHeadKey(rigSession, cid)
	if err != nil {
		s.t.Fatal(err)
	}
	return s.deleted(key)
}

// headGoesWithin runs a pass at each of the case's hours from + first, from + first + 1 and on, and
// fails t unless c's head key holds a value after each pass that started by stays hours after from,
// and holds a deletion marker once a pass that started after from + by has run. A deletion is judged
// by the marker's stored time, when the delete landed, not by its pass's start: it fails landing at
// stays or earlier, and landing past by, except that a by of stays asks the head to go in the first
// pass after stays, whenever that pass's delete lands.
func (s *scaledCollection) headGoesWithin(c *contextClient, from time.Time, first, stays, by float64) {
	s.t.Helper()
	keptPastStays := false
	for hours := first; ; hours++ {
		s.at(from, hours)
		started := s.since(from, s.pass())
		h := s.r.writer.Head(c.sid, c.ctx)
		if !h.Marker {
			switch {
			case h.Value == nil:
				s.t.Fatalf("the pass %.2f hours on left the head neither held nor marked: %+v", started, h)
			case started > by:
				s.t.Fatalf("the head of %s was still held after the pass %.2f hours on, past %v: %+v", c.ctx, started, by, h)
			}
			keptPastStays = started > stays
			continue
		}
		deleted := s.since(from, s.headMarked(c.ctx).Time)
		switch {
		case deleted <= stays:
			s.t.Fatalf("the pass %.2f hours on deleted the head %.2f hours on, which stays until %v", started, deleted, stays)
		case deleted > by && (by > stays || keptPastStays):
			s.t.Fatalf("the pass %.2f hours on deleted the head of %s %.2f hours on, past %v", started, c.ctx, deleted, by)
		}
		return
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

// restoreNotificationsFrom restores ENVOY_NOTIFICATIONS from archive (restoreNotificationsUnsourced)
// with the next epoch's source of the bucket from revision from, so the bucket's head written at from
// lands again. The test stops every replica first.
func restoreNotificationsFrom(t *testing.T, r *rig, archive testnats.StreamSnapshot, from uint64) {
	t.Helper()
	catchuptest.AttachHeadSource(t, r.cluster, restoreNotificationsUnsourced(t, r, archive), from)
}

// restoreNotificationsUnsourced restores ENVOY_NOTIFICATIONS from archive, which loses every message
// stored after it: the stream made again with its catchup-retirements durable, and a recovery record
// that names the restore and gives the stream a new identity. It answers the epoch whose source of
// the bucket the restore attaches last.
func restoreNotificationsUnsourced(t *testing.T, r *rig, archive testnats.StreamSnapshot) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	previous := r.writer.NotificationsIdentity()
	epoch := nextHeadEpoch(t, r.streamInfo(bus.Stream).Config.Sources)
	if err := r.js.DeleteStream(ctx, bus.Stream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatal(err)
	}
	r.cluster.AwaitMetaApplied(t)
	if err := testnats.RestoreStream(ctx, r.operator, bus.Stream, archive); err != nil {
		t.Fatalf("restore %s: %v", bus.Stream, err)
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
	return epoch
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
// an hour past the refresh age later, then a retirement (case 26f). The restore loses the
// registration's records, so the retirement's record lands below the registration's own sequence.
// The pass searches for it from the registration's pair mapped through the recovery chain, finds it
// and dates the retirement by it: the tail check answers retired, and the pass keeps the head and
// the context's text, though the text is older than the delete age, until the delete age after the
// retirement.
func TestARetirementAfterANotificationsRestoreIsNotCollectedEarly(t *testing.T) {
	runScaledCase(t, case26f)
}
func case26f(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	s.oneAtATime = true
	s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	archive := registeredAfterAnArchive(t, r, c)
	text := collectionTopic(t, c.ctx, alphaTopic)
	registeredAt := collectionPresent(t, r, text).Time
	s.at(registeredAt, s.refreshHours()+1)
	s.stop()
	restoreNotificationsFrom(t, r, archive, r.writer.Head(c.sid, c.ctx).Revision)
	s.startPair("b", 2)
	retirement := c.retired()
	retiredAt := recordStoredAt(t, r, c)
	// retiredTail binds a history with no restore, so the step checks the challenge's parts itself.
	what := "the tail check of the retired context"
	challenge := tailChallenge(t, what, native.ContextChallengeRetired, c.tailCheck())
	bindsHead(t, r, c, what, challenge)
	if want := (native.ContextRetirementPair{Seq: retirement, Stream: r.writer.RegistrationStream()}); challenge.Challenge.Retirement == nil || *challenge.Challenge.Retirement != want {
		t.Errorf("%s names the retirement %+v, want %+v", what, challenge.Challenge.Retirement, want)
	}
	s.at(registeredAt, s.deleteHours()+1.5)
	s.pass()
	collectionPresent(t, r, text)
	s.headGoesWithin(c, retiredAt, s.deleteHours()-1.5, s.deleteHours(), s.deleteHours()+2)
}

// A restore of ENVOY_NOTIFICATIONS two hours into a retirement (case 26h). The restore, from an
// archive taken before the registration, loses the registration's and the retirement's records, and
// the bucket's next epoch lands the retirement's head again, below the registration's own sequence.
// The head stays until the delete age after that record, though the retirement is older than the
// delete age earlier, and goes in the first pass after that.
func TestARetiredHeadStaysUntil72HoursAfterANotificationsRestoreInItsLife(t *testing.T) {
	runScaledCase(t, case26h)
}
func case26h(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	s.oneAtATime = true
	s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	archive := registeredAfterAnArchive(t, r, c)
	c.retired()
	s.at(recordStoredAt(t, r, c), 2)
	s.stop()
	restoreNotificationsFrom(t, r, archive, r.writer.Head(c.sid, c.ctx).Revision)
	relandedAt := recordStoredAt(t, r, c)
	s.startPair("b", 2)
	s.headGoesWithin(c, relandedAt, s.deleteHours()-2+0.5, s.deleteHours(), s.deleteHours())
}

// A part of a registration attempt that never sends its manifest, stored under a retired head an
// hour short of the delete age after the retirement (case 26j). The head stays while the part is no
// older than the delete age, and goes within the delete age and two hours of the part's write.
func TestAPartStoredUnderARetiredHeadKeepsTheHeadUntilItIsOlderThan72Hours(t *testing.T) {
	runScaledCase(t, case26j)
}
func case26j(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	s.oneAtATime = true
	s.startPair("a", 0)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	s.at(recordStoredAt(t, r, c), s.deleteHours()-1)
	partAt := stagedPart(t, r, c)
	s.headGoesWithin(c, partAt, 0.5, s.deleteHours(), s.deleteHours()+2)
}

// A restore of ENVOY_NOTIFICATIONS two hours into a retirement, and a part stored under the retired
// head an hour short of the delete age after the retirement (case 26l). The head stays until the
// part is older than the delete age, and goes within the delete age and two hours of the part's
// write. The passes after the part start half an hour after it and come an hour apart.
func TestARestoreAndALatePartUnderARetiredHeadKeepTheHeadUntilThePartIsOlderThan72Hours(t *testing.T) {
	runScaledCase(t, case26l)
}
func case26l(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	s.oneAtATime = true
	s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	archive := registeredAfterAnArchive(t, r, c)
	c.retired()
	retiredAt := recordStoredAt(t, r, c)
	s.at(retiredAt, 2)
	s.stop()
	restoreNotificationsFrom(t, r, archive, r.writer.Head(c.sid, c.ctx).Revision)
	s.startPair("b", 2)
	s.at(retiredAt, s.deleteHours()-1)
	partAt := stagedPart(t, r, c)
	s.headGoesWithin(c, partAt, 0.5, s.deleteHours(), s.deleteHours()+2)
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

// ENVOY_NOTIFICATIONS, keeping records for the case's delete age, is restored once before a
// retirement; parts of a registration attempt that never sends its manifest are stored under the
// retired head at two passes after the retirement, the second an hour short of the delete age; an
// archive is taken before the pass half an hour past the retirement's own record's expiry; and the
// stream is restored again from that archive once the first part is older than the delete age,
// before the second is (case 26n, at case26nSchedule's hours). The archive holds no record of the
// head, whose own record has left by then, so the restore sources again the head the retirement
// wrote, and that record is the second restore's first sourced record. A test writer's sync before
// each pass keeps the heads provable once their records leave by age. The head stays until that
// record has left by age, about the delete age after the restore, and goes within the delete age
// and two hours of the restore. The passes after the restore start past the restore, the two
// replicas' starts and both parts' delete ages, and come half an hour before and after the delete
// age of that record.
func TestARetiredHeadWaitsForTheLatestRestoresFirstSourcedRecordToLeave(t *testing.T) {
	runScaledCase(t, case26n)
}
func case26n(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	s.startPair("a", 0)
	s.each = func() { syncNow(t, r) }
	s.oneAtATime = true
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	landedHead(t, r, c)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-notifications-restore-once", PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID: "notifications-restored-once", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	when := case26nSchedule
	s.at(time.Now(), when.firstRestore)
	c.retired()
	retiredAt := recordStoredAt(t, r, c)
	var archive testnats.StreamSnapshot
	for _, hours := range []float64{when.parts[0], when.parts[1], when.archive} {
		s.at(retiredAt, hours)
		if hours < when.archive {
			stagedPart(t, r, c)
		} else {
			archive = notificationsArchive(t, r)
		}
		s.pass()
		if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Value == nil {
			t.Fatalf("the pass %v hours after the retirement deleted the head before the second restore", hours)
		}
	}
	s.stop()
	s.at(retiredAt, when.restore)
	restoreNotificationsFrom(t, r, archive, r.writer.Head(c.sid, c.ctx).Revision)
	relandedAt := recordStoredAt(t, r, c)
	s.startPair("b", 2)
	s.headGoesWithin(c, relandedAt, when.firstPass, s.deleteHours(), s.deleteHours()+2)
}

// passTimer is a timer that a replica's collection run asked for through Hooks.PassTimer: its
// duration, its context, which ends once run no longer waits for it, the channel the test fires it
// on, which buffers nothing, and whether run asked for it while the test held a pass (meanwhile).
// run waits in the hook until the test closes resume.
type passTimer struct {
	ctx       context.Context
	d         time.Duration
	meanwhile bool
	fire      chan time.Time
	resume    chan struct{}
}

// fireWithin sends one firing on the timer, waiting at most bound for run to receive it, and
// answers whether run did.
func (timer passTimer) fireWithin(bound time.Duration) bool {
	expired := time.NewTimer(bound)
	defer expired.Stop()
	select {
	case timer.fire <- time.Now():
		return true
	case <-expired.C:
		return false
	}
}

// fired sends one firing on the timer and fails t unless run receives it within five seconds, which
// bound a loaded machine's delay: run waits on each timer it asked for until the timer fires or run
// stops it.
func (timer passTimer) fired(t *testing.T, what string) {
	t.Helper()
	if !timer.fireWithin(5 * time.Second) {
		t.Fatalf("run did not receive %s within 5 seconds", what)
	}
}

// passTimers hands the test each timer the collection's run asks for, in order, marks each that run
// asks for while held is set, and keeps each it gave run.
type passTimers struct {
	asked chan passTimer
	held  atomic.Bool
	mu    sync.Mutex
	given []passTimer
}

func newPassTimers() *passTimers { return &passTimers{asked: make(chan passTimer)} }

// hook is a replica's Hooks.PassTimer.
func (p *passTimers) hook(ctx context.Context, d time.Duration) <-chan time.Time {
	timer := passTimer{ctx: ctx, d: d, meanwhile: p.held.Load(), fire: make(chan time.Time), resume: make(chan struct{})}
	select {
	case p.asked <- timer:
	case <-ctx.Done():
		return timer.fire
	}
	select {
	case <-timer.resume:
	case <-ctx.Done():
	}
	p.mu.Lock()
	p.given = append(p.given, timer)
	p.mu.Unlock()
	return timer.fire
}

// live is each timer the hook gave run whose context run has not ended.
func (p *passTimers) live() []passTimer {
	p.mu.Lock()
	defer p.mu.Unlock()
	var live []passTimer
	for _, timer := range p.given {
		if timer.ctx.Err() == nil {
			live = append(live, timer)
		}
	}
	return live
}

// next is the next timer run asks for, with run held in the hook until the test closes its resume.
// It fails t on a timer run asked for while the test held a pass.
func (p *passTimers) next(t *testing.T, what string) passTimer {
	t.Helper()
	timer := testwait.Receive(t, what, p.asked)
	if timer.meanwhile {
		t.Fatalf("run asked for %s, a timer of %s, while the test held a pass", what, timer.d)
	}
	return timer
}

// take is the next timer run asks for, with run let go on at once.
func (p *passTimers) take(t *testing.T, what string) passTimer {
	t.Helper()
	timer := p.next(t, what)
	close(timer.resume)
	return timer
}

// firstPassMark is the hour mark of the first pass that a replica's own run starts, with run let go
// on, for a run whose passEvery is every; the test calls it once the replica serves. A pass that
// falls due while the replica serves nothing does not start, and run asks for the wait after it, a
// timer of at most every, in place of an hour mark. A replica serves only once the first sending
// connection that it dials after its start wait is usable, so its first pass can fall due before
// that: firstPassMark fires that one wait, and the pass after it must start.
func (p *passTimers) firstPassMark(t *testing.T, every time.Duration) passTimer {
	t.Helper()
	timer := p.take(t, "the first pass's hour mark")
	if timer.d > every {
		return timer
	}
	timer.fired(t, "the wait after the pass that fell due before the replica served")
	if timer = p.take(t, "the first pass's hour mark"); timer.d <= every {
		t.Fatalf("run asked for another wait, of %s, after the pass that fell due before the replica served: the replica that serves started no pass", timer.d)
	}
	return timer
}

// passEdge is a pass's entry or its exit, as the replica's Hooks.PassEntered and Hooks.PassExited
// saw it. An exit carries how long the pass took from its entry, a hold at its entry left out, and
// how many requests it sent under a context of scaledPassRequests.
type passEdge struct {
	entered  bool
	took     time.Duration
	requests int64
}

// passEdges is a replica's Hooks.PassEntered and Hooks.PassExited. It hands the test each pass's
// entry and exit in order, also once the pass's context ended, holds the pass after holdNext at its
// entry with timers.held set until the test ends the hold, and counts entries that overlap a pass.
type passEdges struct {
	timers   *passTimers
	edges    chan passEdge
	running  atomic.Int32
	overlaps atomic.Int32
	armed    atomic.Pointer[chan struct{}]
	test     context.Context
	mu       sync.Mutex
	began    time.Time
	from     int64
}

func newPassEdges(timers *passTimers, test context.Context) *passEdges {
	return &passEdges{timers: timers, test: test, edges: make(chan passEdge, 16)}
}

// holdNext holds the next pass at its entry, and answers the function that clears timers.held and
// ends the hold.
func (p *passEdges) holdNext() (release func()) {
	hold := make(chan struct{})
	p.armed.Store(&hold)
	var once sync.Once
	return func() {
		once.Do(func() {
			p.timers.held.Store(false)
			close(hold)
		})
	}
}

func (p *passEdges) entered(ctx context.Context) {
	if p.running.Add(1) > 1 {
		p.overlaps.Add(1)
	}
	hold := p.armed.Swap(nil)
	if hold != nil {
		p.timers.held.Store(true)
	}
	p.send(passEdge{entered: true})
	if hold != nil {
		select {
		case <-*hold:
		case <-ctx.Done():
		}
	}
	p.mu.Lock()
	p.began, p.from = time.Now(), requestsOf(ctx)
	p.mu.Unlock()
}

func (p *passEdges) exited(ctx context.Context) {
	p.running.Add(-1)
	p.mu.Lock()
	edge := passEdge{took: time.Since(p.began), requests: requestsOf(ctx) - p.from}
	p.mu.Unlock()
	p.send(edge)
}

func (p *passEdges) send(edge passEdge) {
	select {
	case p.edges <- edge:
	case <-p.test.Done():
	}
}

// entry fails t unless a pass enters within bound, and unless every pass before it had exited.
func (p *passEdges) entry(t *testing.T, what string, bound time.Duration) {
	t.Helper()
	edge, ok := testwait.Within(p.edges, bound)
	switch {
	case !ok:
		t.Fatalf("%s did not come within %s", what, bound)
	case !edge.entered:
		t.Fatalf("a pass exited where the test waited for %s", what)
	case p.overlaps.Load() > 0:
		t.Fatalf("%s came while an earlier pass had not exited", what)
	}
}

// exit is the next pass's exit; it fails t on an entry.
func (p *passEdges) exit(t *testing.T, what string) passEdge {
	t.Helper()
	edge := testwait.Receive(t, what, p.edges)
	if edge.entered {
		t.Fatalf("a pass entered where the test waited for %s", what)
	}
	return edge
}

// requestsOf is how many requests ctx's pass has sent so far, where ctx counts them
// (scaledPassRequests).
func requestsOf(ctx context.Context) int64 {
	if requests, ok := ctx.Value(scaledPassRequests{}).(*atomic.Int64); ok {
		return requests.Load()
	}
	return 0
}

// A pass past its hour (case 26i), on the case's clock, which no pass holds. The test sees each
// timer the collection's run asks for (Hooks.PassTimer), fires it when it chooses, and fails on one
// that run asks for while a pass is held; it sees each pass's entry and exit (Hooks.PassEntered,
// Hooks.PassExited) and fails on an entry before the pass before has exited. A creation record
// written the delete age before is met by a pass that starts just before it turns due, the case's
// shortest interval before, then by the next pass an hour later, which the test holds at its entry,
// before its scan, for an hour; released, it writes its collection record, the head goes within the
// delete age and two hours of its write, and with no mark fired the series reads 0. Two more
// creation records, written before the first pass, due by then and holding no collection record,
// meet the third pass, held at its entry: with its hour mark fired the series reads 1, served as a
// counter, and through three more hours, at each of which every timer run has not stopped is fired
// again, it still reads 1. Released, the pass writes both records and deletes both heads, and run
// asks at once for the next hour mark. The fourth pass enters without that mark firing, the series
// still reading 1 while it is held at its entry, and with its mark fired it is counted, 2;
// released, the fifth enters the same way.
func TestAPassPastItsHourIsCountedOnceGoesOnToItsEndAndTheNextStartsWhenItEnds(t *testing.T) {
	runScaledCase(t, case26i)
}
func case26i(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	timers := newPassTimers()
	edges := newPassEdges(timers, t.Context())
	first, second, third := contextIDOf(t, rigSession, 0), contextIDOf(t, rigSession, 1), contextIDOf(t, rigSession, 2)
	a := s.start("a", 0, replicaConfig{hooks: catchup.Hooks{PassTimer: timers.hook, PassEntered: edges.entered, PassExited: edges.exited}})
	unfinished := func() int64 { return scrape(t, a.service).values[catchup.CollectionPassesUnfinishedSeries] }
	r.writer.Landed(rigSession, first, r.writer.WriteHead(rigSession, first, listenerwire.CatchupContextCreation{Create: true}, 0))
	key, err := native.ContextHeadKey(rigSession, first)
	if err != nil {
		t.Fatal(err)
	}
	written := collectionPresent(t, r, key).Time
	s.at(written, 1.8)
	for _, cid := range []string{second, third} {
		r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0))
	}
	justBefore := float64(s.c.shortest) / float64(time.Hour)
	s.at(written, s.deleteHours()-justBefore)
	var requests atomic.Int64
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), scaledPassRequests{}, &requests))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.collector(a).Run(ctx) }()

	waits := collectorWaits(t, a)
	timers.take(t, "the first pass's hour mark")
	edges.entry(t, "the first pass's entry", 5*time.Second)
	pass := edges.exit(t, "the first pass's exit")
	s.record(pass.took, pass.requests)
	wait := timers.take(t, "the wait after the first pass")
	s.noTimeout()
	waitedAtMostTwice(t, a, "the first pass", waits)
	waits = collectorWaits(t, a)
	if wait.d <= 0 || wait.d >= s.c.hour {
		t.Fatalf("after the first pass run waits %s, want less than the hour, %s", wait.d, s.c.hour)
	}
	if h := r.writer.Head(rigSession, first); h.Marker {
		t.Fatalf("the pass before the creation record turned due deleted it: %+v", h)
	}
	s.at(written, s.deleteHours()+1-justBefore)
	releaseSecond := edges.holdNext()
	defer releaseSecond()
	wait.fired(t, "the wait after the first pass")
	timers.take(t, "the second pass's hour mark")
	edges.entry(t, "the second pass's entry", 5*time.Second)
	s.at(time.Now(), 1)
	releaseSecond()
	pass = edges.exit(t, "the second pass's exit")
	s.record(pass.took, pass.requests)

	mark := timers.next(t, "the third pass's hour mark, with no wait")
	waitedAtMostTwice(t, a, "the second pass", waits)
	waits = collectorWaits(t, a)
	if mark.d != s.c.hour {
		t.Fatalf("after the second pass run asked for a timer of %s, want the third pass's hour mark, %s", mark.d, s.c.hour)
	}
	marker := s.headMarked(first)
	if age := s.since(written, marker.Time); age > s.deleteHours()+2 {
		t.Fatalf("the creation record went %.2f hours after its write, past the delete age and two hours, %v", age, s.deleteHours()+2)
	}
	if n := unfinished(); n != 0 {
		t.Fatalf("the series reads %d after two passes that ended before their hour marks, want 0", n)
	}
	s.at(written, s.deleteHours()+2)
	releaseThird := edges.holdNext()
	defer releaseThird()
	close(mark.resume)
	edges.entry(t, "the third pass's entry", 5*time.Second)
	heldAt := time.Now()
	if n := unfinished(); n != 0 {
		t.Fatalf("the series reads %d with the third pass held before its hour mark fired, want 0", n)
	}
	mark.fired(t, "the third pass's hour mark")
	// The hour mark counts the pass just after run receives it.
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return unfinished() == 1 }) {
		t.Fatalf("the series reads %d after the third pass's hour mark fired, want the pass counted once", unfinished())
	}
	if kind := scrape(t, a.service).types[catchup.CollectionPassesUnfinishedSeries]; kind != "counter" {
		t.Errorf("%s is served as %q, want a counter", catchup.CollectionPassesUnfinishedSeries, kind)
	}
	// Three more of the case's hours pass with the pass held. At each, every timer run has not
	// stopped is fired once, the third pass's own mark among them; a right build receives none of
	// them, so a firing waits a second for run and goes.
	for hour := 1; hour <= 3; hour++ {
		s.at(heldAt, float64(hour))
		for _, timer := range timers.live() {
			received := timer.fireWithin(time.Second)
			if n := unfinished(); n > 1 {
				t.Fatalf("the series reads %d after a timer of %s fired again %d hours into the third pass's hold, want 1", n, timer.d, hour)
			}
			if received && testwait.Holds(time.Second, 20*time.Millisecond, func() bool { return unfinished() > 1 }) {
				t.Fatalf("the series reads %d after run received a timer of %s fired again %d hours into the third pass's hold, want 1", unfinished(), timer.d, hour)
			}
		}
	}
	releaseThird()

	pass = edges.exit(t, "the third pass's exit")
	s.record(pass.took, pass.requests)
	next := timers.next(t, "the next timer after the third pass's release")
	if next.d != s.c.hour {
		t.Fatalf("after the third pass run asked for a timer of %s, want the next pass's hour mark at once, %s", next.d, s.c.hour)
	}
	s.headMarked(second)
	s.headMarked(third)
	if n := unfinished(); n != 1 {
		t.Fatalf("the series reads %d after the third pass, want 1", n)
	}
	waitedAtMostTwice(t, a, "the third pass", waits)

	// The next pass starts once run is let go on, with no timer fired.
	release := edges.holdNext()
	defer release()
	close(next.resume)
	edges.entry(t, "the fourth pass's entry, with no timer fired", 5*time.Second)
	if testwait.Holds(time.Second, 20*time.Millisecond, func() bool { return unfinished() != 1 }) {
		t.Fatalf("the series reads %d at the fourth pass's entry, before its hour mark fired, want the third pass counted once, 1", unfinished())
	}
	next.fired(t, "the fourth pass's hour mark")
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return unfinished() == 2 }) {
		t.Fatalf("the series reads %d after the fourth pass's hour mark fired, want the second late pass in a row counted, 2", unfinished())
	}
	release()
	pass = edges.exit(t, "the fourth pass's exit")
	s.record(pass.took, pass.requests)
	if n := unfinished(); n != 2 {
		t.Fatalf("the series reads %d after the fourth pass, want 2", n)
	}
	fifth := timers.next(t, "the next timer after the fourth pass")
	if fifth.d != s.c.hour {
		t.Fatalf("after the fourth pass run asked for a timer of %s, want the next pass's hour mark at once, %s", fifth.d, s.c.hour)
	}
	release = edges.holdNext()
	defer release()
	close(fifth.resume)
	edges.entry(t, "the fifth pass's entry, with no timer fired", 5*time.Second)
	cancel()
	if err := testwait.Receive(t, "the collection run's end", done); err != nil {
		t.Fatal(err)
	}
	s.noTimeout()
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
// its head that the test makes from BucketWriting, just before the replica's write. The replica's
// first pass, which meets every head the bucket's index lists, runs before any of these keys is
// written; the passes below are later ones under the same bucket identity. The target's head key
// turns 48 hours old just after the first of them starts, so that pass skips it. The next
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
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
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
	go func() { done <- catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}).Run(ctx) }()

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

func TestAPassWritesTheWitnessForTailAndRetryAfterExpiry(t *testing.T) {
	r := newRig(t, rigConfig{})
	state := testWrittenResolution(t, r, "24d")
	c := state.c
	before := r.writer.Head(c.sid, c.ctx)
	registration := before.Value.Registration
	new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
	a := r.start("a", 0, replicaConfig{now: func() time.Time { return time.Now().Add(49 * time.Hour) }})
	collectionPass(t, passCollector(a))
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Registration.Witness == nil || h.Value.Registration.Witness.Seq != new40.Seq || h.Value.Registration.Witness.Stream != new40.Stream || h.Revision == before.Revision {
		raw, _ := json.Marshal(h)
		t.Errorf("the pass left no witness of new40 in the head %s, want %+v over revision %d", raw, new40, before.Revision)
	}
	state.expireThrough = r.writer.Landed(c.sid, c.ctx, h.Revision)
	state.expireRecords(t, r)
	stopReplica(t, a)
	landSync(t, r)
	r.start("b", 1, replicaConfig{})

	const tailWhat = "the tail check after new40 expired"
	revision, last := headRevision(t, r, c), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	tail := c.tailCheck()
	for range tailRetries {
		if tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
			break
		}
		tail = c.tailCheck()
	}
	if tail.Result == nil || tail.Result.Registration.Change != registration.ID || tail.Result.Registration.Seq != new40.Seq || tail.Result.Registration.Stream != new40.Stream {
		t.Errorf("%s answered %s, want the registration %s at new40 %+v", tailWhat, encoded(tail), registration.ID, new40)
	}
	committedNothing(t, r, c, tailWhat, revision, last)

	const retryWhat = "the registration's retry after new40 expired"
	revision, last = headRevision(t, r, c), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	retry := c.registerWith(retryOf(state.registration))
	for range unavailableRetries {
		if retry.Refusal == nil || retry.Refusal.Refused != native.ContextRefusalUnavailable {
			break
		}
		retry = c.registerWith(retryOf(state.registration))
	}
	if retry.Result == nil || retry.Result.Commit.Change != state.registration.Change || retry.Result.Commit.RegistrationSeq != new40.Seq || retry.Result.Commit.RegistrationStream != new40.Stream || retry.Result.Commit.Seq != new40.Seq {
		raw, _ := json.Marshal(retry)
		t.Errorf("%s answered %s, want the registration %s at new40 %+v with seq %d", retryWhat, raw, state.registration.Change, new40, new40.Seq)
	}
	committedNothing(t, r, c, retryWhat, revision, last)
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

// Catch-up takes neither the delete marker nor the purge marker of a head key for a record (case
// (14)). Read after the collection deletes a retired context's head key, and again after a test
// identity purges the head key of a registered context, the context holds no head: a staged store
// under it is refused with the unregistered refusal and stores nothing.
func TestAHeadKeyDeletedOrPurgedHoldsNoHeadForAStore(t *testing.T) {
	for _, row := range []struct {
		name  string
		empty func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient)
	}{
		{"collected", func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient) {
			c.retired()
			clock.advance(73 * time.Hour)
			attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
			if err := attempt.Collect(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			r.writer.Landed(rigSession, c.ctx, r.writer.Head(rigSession, c.ctx).Revision)
			if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
		}},
		{"purged", func(t *testing.T, r *rig, _ *replica, _ *collectionClock, c *contextClient) {
			kv, err := r.js.KeyValue(testnats.Context(t), native.ContextRecordsBucket)
			if err != nil {
				t.Fatal(err)
			}
			key, _ := native.ContextHeadKey(rigSession, c.ctx)
			if err := kv.Purge(testnats.Context(t), key); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered("notifications.test.collect.marker")
			row.empty(t, r, a, clock, c)
			if h := r.writer.Head(rigSession, c.ctx); !h.Marker {
				t.Fatalf("the %s head key holds %+v, want its marker", row.name, h)
			}
			staged, err := native.ContextStagedKey(rigSession, c.ctx, newChangeID(), 0)
			if err != nil {
				t.Fatal(err)
			}
			err = catchup.EnsureKeyForTest(testnats.Context(t), a.service, rigSession, c.ctx, staged, []byte("part"))
			if refusal, ok := catchup.RefusalOf(err); !ok || refusal.Code != listenerwire.CatchupRefusalUnknown {
				t.Errorf("a staged store under the %s head key answered %v, want the unregistered refusal %q", row.name, err, listenerwire.CatchupRefusalUnknown)
			}
			if msg, held := collectionKey(t, r, staged); held {
				t.Errorf("a staged store under the %s head key stored %+v, want nothing stored", row.name, msg)
			}
		})
	}
}
