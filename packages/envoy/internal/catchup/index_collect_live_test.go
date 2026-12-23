//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// indexValue is the value of the follower index key of topic's text in c's context, or with pattern
// of its pattern index key: built from c's session and context, and the topic.
func indexValue(t *testing.T, c *contextClient, topic string, pattern bool) []byte {
	t.Helper()
	var value []byte
	var err error
	if pattern {
		value, err = listenerwire.EncodeCatchupPatternIndex(c.sid, c.ctx, topic)
	} else {
		value, err = listenerwire.EncodeCatchupFollowerIndex(c.sid, c.ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// loseKey removes every message of key from the bucket's stream (purgeKey), so that the leader's
// index no longer lists its subject, as a restore that lost the key leaves it.
func loseKey(t *testing.T, r *rig, key string) {
	t.Helper()
	if err := purgeKey(testnats.Context(t), r, catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key); err != nil {
		t.Fatal(err)
	}
	if msg, held := collectionKey(t, r, key); held {
		t.Fatalf("the purged key %s still holds %+v", key, msg)
	}
}

// markKey writes a delete marker on key conditional on the revision it holds, as a delete of the key
// does, and answers the marker's revision.
func markKey(t *testing.T, r *rig, key string) uint64 {
	t.Helper()
	msg := collectionPresent(t, r, key)
	marker := bus.SubjectWrite{Subject: msg.Subject, Header: map[string][]string{"KV-Operation": {"DEL"}}}
	seq, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, marker, "", msg.Sequence)
	if err != nil {
		t.Fatalf("delete the key %s at %d: %v", key, msg.Sequence, err)
	}
	return seq
}

// rewriteKey stores value under key over the revision it holds, a value or a marker.
func rewriteKey(t *testing.T, r *rig, key string, value []byte) uint64 {
	t.Helper()
	msg, held := collectionKey(t, r, key)
	if !held {
		t.Fatalf("the key %s holds no message to write over", key)
	}
	return r.writer.WriteKey(key, value, msg.Sequence)
}

// recordedReads is each stream message get a replica sent on its storage and its pinned connection,
// each answered by the leader.
type recordedReads struct {
	mu    sync.Mutex
	reads []bus.StreamRead
}

func (rr *recordedReads) answer(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
	rr.mu.Lock()
	rr.reads = append(rr.reads, read)
	rr.mu.Unlock()
	return leader()
}

func recordReads(t *testing.T, a *replica) *recordedReads {
	t.Helper()
	rr := &recordedReads{}
	t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, rr.answer))
	answerPinnedReads(t, a, rr.answer)
	return rr
}

// requireIndexReadByItsSubject fails t unless the replica read the follower index key follower by
// its own subject with last_by_subj, and never read a filter over the follower index keys.
func requireIndexReadByItsSubject(t *testing.T, rr *recordedReads, follower string) {
	t.Helper()
	rr.mu.Lock()
	defer rr.mu.Unlock()
	prefix := "$KV." + native.ContextRecordsBucket + "." + listenerwire.CatchupFollowerIndexKeyToken + "."
	read := false
	for _, r := range rr.reads {
		if strings.HasPrefix(r.Subject, prefix) && strings.ContainsAny(r.Subject, "*>") {
			t.Errorf("the replica read the follower index keys by the filter %s from %d, want each read by its own subject", r.Subject, r.Seq)
		}
		read = read || (r.Subject == "$KV."+native.ContextRecordsBucket+"."+follower && r.Seq == 0)
	}
	if !read {
		t.Errorf("the replica never read the follower index key %s by its subject with last_by_subj", follower)
	}
}

// A needed text more than 48 hours old is stored again alone: one put of the bytes read, naming its
// head in Envoy-Context-Head, in no batch with an index key. Its follower index key, as old, is
// stored again apart, built from the head key's session and context and fenced on the head. The
// collector reads that key by its own subject with last_by_subj and reads no filter over the
// follower index keys.
func TestCollectionStoresANeededTextAgainWithNoIndexKey(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	const topic = "notifications.test.collect.again.alone"
	c.registered(topic)
	text := collectionTopic(t, c.ctx, topic)
	follower, _ := indexKeysOf(t, c, topic, false)
	textBefore, followerBefore := collectionPresent(t, r, text), collectionPresent(t, r, follower)
	headKey, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	reads := recordReads(t, a)
	clock.advance(49 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	textAfter := collectionPresent(t, r, text)
	if textAfter.Sequence <= textBefore.Sequence || !bytes.Equal(textAfter.Data, textBefore.Data) {
		t.Errorf("the 49-hour-old text is %q at %d, want it stored again from %q at %d", textAfter.Data, textAfter.Sequence, textBefore.Data, textBefore.Sequence)
	}
	if id := headerValueOf(textAfter.Header, "Nats-Batch-Id"); id != "" {
		t.Errorf("the collector's store again of the text carries %v, want it alone, in no batch", textAfter.Header)
	}
	if named := headerValueOf(textAfter.Header, contextHeadHeader); named != headKey {
		t.Errorf("the collector's store again of the text names %q in %s, want %s", named, contextHeadHeader, headKey)
	}
	followerAfter := collectionPresent(t, r, follower)
	if followerAfter.Sequence <= followerBefore.Sequence || !bytes.Equal(followerAfter.Data, indexValue(t, c, topic, false)) {
		t.Errorf("the 49-hour-old follower index key is %q at %d, want it stored again, built, after %d", followerAfter.Data, followerAfter.Sequence, followerBefore.Sequence)
	}
	if id := headerValueOf(followerAfter.Header, "Nats-Batch-Id"); id != "" {
		t.Errorf("the collector's store again of the follower index key carries %v, want it alone, in no batch", followerAfter.Header)
	}
	requireFencedAt(t, "the collector's store again of the follower index key", headKey, headRevision(t, r, c), followerAfter)
	requireIndexReadByItsSubject(t, reads, follower)
}

// A needed index key that holds no value is stored, built from the head key's session and context
// and fenced on the head, only once R1's two reads find its subject unlisted or holding a marker. A
// first read that answers "no message" for a key the leader's index lists is read again and finds
// the key, which is left; a key that both reads miss is left to a later pass, and the pass goes on.
func TestCollectionStoresAMissingIndexKeyOnlyAfterTwoReadsFindItUnlisted(t *testing.T) {
	const topic = "notifications.test.collect.index.missing"
	for _, row := range []struct {
		name string
		// lose takes key's value from the replica a's pass, and answers how many of the pass's reads
		// of it missed, nil where none is missed.
		lose   func(t *testing.T, r *rig, a *replica, key string) *atomic.Int64
		stored bool
	}{
		{"unlisted", func(t *testing.T, r *rig, _ *replica, key string) *atomic.Int64 { loseKey(t, r, key); return nil }, true},
		{"marker", func(t *testing.T, r *rig, _ *replica, key string) *atomic.Int64 { markKey(t, r, key); return nil }, true},
		{"one_miss", func(t *testing.T, _ *rig, a *replica, key string) *atomic.Int64 {
			var first atomic.Bool
			missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
				return read.Subject == "$KV."+native.ContextRecordsBucket+"."+key && first.CompareAndSwap(false, true)
			})
			return missed
		}, false},
		{"persisting_miss", func(t *testing.T, _ *rig, a *replica, key string) *atomic.Int64 {
			missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
				return read.Subject == "$KV."+native.ContextRecordsBucket+"."+key
			})
			return missed
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered(topic)
			follower, _ := indexKeysOf(t, c, topic, false)
			missed := row.lose(t, r, a, follower)
			before, _ := collectionKey(t, r, follower)
			collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
			after, held := collectionKey(t, r, follower)
			if !row.stored {
				if n := missed.Load(); n == 0 || (row.name == "one_miss" && n != 1) {
					t.Fatalf("the pass's reads of %s missed %d times, want the row's misses", follower, n)
				}
				if !held || after.Sequence != before.Sequence {
					t.Fatalf("the follower index key that the leader's index lists holds %+v (held %v) after the pass, want it left at %d", after, held, before.Sequence)
				}
				return
			}
			if !held || len(after.Header["KV-Operation"]) != 0 || after.Sequence <= before.Sequence || !bytes.Equal(after.Data, indexValue(t, c, topic, false)) {
				t.Fatalf("the missing follower index key holds %+v (held %v) after the pass, want it stored, built, after %d", after, held, before.Sequence)
			}
			headKey, err := native.ContextHeadKeySubject(c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			requireFencedAt(t, "the collector's store of the missing follower index key", headKey, headRevision(t, r, c), after)
		})
	}
}

// An index key goes once its topic is not in the context's follows and no commit of the last 72
// hours touched it, with the 72-hour marker, whatever the registration's accepted set holds, which
// still keeps the text; a followed topic keeps its index key. Once the context's retirement took
// effect more than 72 hours ago, each of its index keys goes.
func TestCollectionDeletesTheIndexKeyOfALeftTopicAfter72Hours(t *testing.T) {
	const plain, pattern, kept = "notifications.test.collect.left.plain", "notifications.test.collect.left.*.pattern", "notifications.test.collect.left.kept"
	indexKeys := func(t *testing.T, c *contextClient) []string {
		t.Helper()
		plainFollower, _ := indexKeysOf(t, c, plain, false)
		patternFollower, patternKey := indexKeysOf(t, c, pattern, true)
		return []string{plainFollower, patternFollower, patternKey}
	}
	t.Run("unfollowed", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		clock := &collectionClock{}
		a := r.start("a", 0, replicaConfig{now: clock.now})
		c := r.contextOf(1, rigSession, 0)
		c.registered(plain, pattern, kept)
		c.unfollowed(plain, pattern)
		clock.advance(73 * time.Hour)
		collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
		for _, key := range indexKeys(t, c) {
			collectionDeleted(t, r, key, "72h")
		}
		for _, topic := range []string{plain, pattern, kept} {
			collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
		}
		follower, _ := indexKeysOf(t, c, kept, false)
		collectionPresent(t, r, follower)
	})
	t.Run("retired", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		clock := &collectionClock{}
		a := r.start("a", 0, replicaConfig{now: clock.now})
		c := r.contextOf(1, rigSession, 0)
		c.registered(plain, pattern)
		c.retired()
		clock.advance(73 * time.Hour)
		collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
		for _, key := range indexKeys(t, c) {
			collectionDeleted(t, r, key, "72h")
		}
	})
}

// A context retired more than 72 hours ago loses its index keys in the fourth step, before its head.
// The head delete's read of the context's live keys covers its pattern index keys, by the listing of
// w.<ckey>.>, and its known follower index keys, each read by its subject: a w key or a known f key
// that holds a value when the fifth step reads keeps the head, and the next pass collects the key
// and then the head.
func TestCollectionDeletesIndexKeysBeforeTheHeadAndTheHeadDeleteSeesThem(t *testing.T) {
	const plain, pattern = "notifications.test.collect.head.plain", "notifications.test.collect.head.*.pattern"
	retiredContext := func(t *testing.T) (*rig, *replica, *contextClient) {
		t.Helper()
		r := newRig(t, rigConfig{})
		clock := &collectionClock{}
		a := r.start("a", 0, replicaConfig{now: clock.now})
		c := r.contextOf(1, rigSession, 0)
		c.registered(plain, pattern)
		c.retired()
		clock.advance(73 * time.Hour)
		return r, a, c
	}
	t.Run("before_the_head", func(t *testing.T) {
		r, a, c := retiredContext(t)
		collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
		head, err := native.ContextHeadKey(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		headMarker := collectionDeleted(t, r, head, "72h")
		plainFollower, _ := indexKeysOf(t, c, plain, false)
		patternFollower, patternKey := indexKeysOf(t, c, pattern, true)
		for _, key := range []string{plainFollower, patternFollower, patternKey} {
			if marker := collectionDeleted(t, r, key, "72h"); marker.Sequence >= headMarker.Sequence {
				t.Errorf("the index key %s was deleted at %d, after the head at %d", key, marker.Sequence, headMarker.Sequence)
			}
		}
	})
	for _, row := range []struct {
		name string
		key  func(t *testing.T, c *contextClient) (string, []byte)
	}{
		{"live_w_key", func(t *testing.T, c *contextClient) (string, []byte) {
			_, patternKey := indexKeysOf(t, c, pattern, true)
			return patternKey, indexValue(t, c, pattern, true)
		}},
		{"live_f_key", func(t *testing.T, c *contextClient) (string, []byte) {
			follower, _ := indexKeysOf(t, c, plain, false)
			return follower, indexValue(t, c, plain, false)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, a, c := retiredContext(t)
			collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
			attempt, err := collector.ScanContext(testnats.Context(t), c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range []func(context.Context) error{attempt.Prove, attempt.Fallback, attempt.Collect} {
				if err := step(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
			}
			key, value := row.key(t, c)
			collectionDeleted(t, r, key, "72h")
			rewriteKey(t, r, key, value)
			if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Collect == nil {
				t.Fatalf("the head delete left the live index key %s with the head %+v, want the head kept with its collection record", key, h)
			}
			collectionPass(t, collector)
			collectionDeleted(t, r, key, "72h")
			head, err := native.ContextHeadKey(c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			collectionDeleted(t, r, head, "72h")
		})
	}
}

// A needed index key whose value does not decode, or names another context, is stored again at
// once, however young, built from the head key's session and context, and for a pattern index key
// the topic's text, and fenced on the head.
func TestCollectionStoresAgainAnIndexKeyWhoseValueDoesNotMatch(t *testing.T) {
	const topic = "notifications.test.collect.mismatch.*.pattern"
	for _, row := range []struct {
		name  string
		wrong func(t *testing.T, r *rig) (follower, pattern []byte)
	}{
		{"undecodable", func(*testing.T, *rig) ([]byte, []byte) {
			return []byte("not an index value"), []byte("not\nan index\nvalue.*")
		}},
		{"other_context", func(t *testing.T, r *rig) ([]byte, []byte) {
			other := r.contextOf(1, rigSession, 1)
			return indexValue(t, other, topic, false), indexValue(t, other, topic, true)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered(topic)
			follower, patternKey := indexKeysOf(t, c, topic, true)
			wrongFollower, wrongPattern := row.wrong(t, r)
			rewritten := map[string]uint64{follower: rewriteKey(t, r, follower, wrongFollower), patternKey: rewriteKey(t, r, patternKey, wrongPattern)}
			collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
			headKey, err := native.ContextHeadKeySubject(c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			head := headRevision(t, r, c)
			for key, want := range map[string][]byte{follower: indexValue(t, c, topic, false), patternKey: indexValue(t, c, topic, true)} {
				msg := collectionPresent(t, r, key)
				if msg.Sequence <= rewritten[key] || !bytes.Equal(msg.Data, want) {
					t.Errorf("the index key %s holds %q at %d after the pass, want %q stored again after the wrong value at %d", key, msg.Data, msg.Sequence, want, rewritten[key])
					continue
				}
				requireFencedAt(t, "the collector's store again of a mismatched index key", headKey, head, msg)
			}
		})
	}
}

// The first pass under a bucket identity that the replica's previous pass did not read meets every
// head that the bucket's index lists, and each later pass under that identity meets again each
// context that an earlier one left unproved, until a pass finishes it. A restore loses a follower
// index key of a followed topic while every key of the context is under 48 hours old. In
// first_pass the first pass under the restored identity proves the context and stores the key. In
// next_pass the head is written again after the restore, above restored_through, and the source's
// landing of that write is held through the first pass, which leaves the context unproved; the next
// pass, once the write has landed, meets the context again, proves it and stores the key.
func TestAFirstPassUnderARestoredIdentityMeetsEveryHeadAndRestoresItsIndexKeys(t *testing.T) {
	const topic = "notifications.test.collect.restored.index"
	for _, row := range []struct {
		name     string
		heldHead bool
	}{{"first_pass", false}, {"next_pass", true}} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered(topic)
			collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{})
			collectionPass(t, collector)
			follower, _ := indexKeysOf(t, c, topic, false)
			loseKey(t, r, follower)
			snapshot := snapshotBucket(t, r)
			epoch := nextHeadEpoch(t, r.streamInfo(bus.Stream).Config.Sources)
			restoreBucketFrom(t, r, c, snapshot)
			if row.heldHead {
				pauseHeadSource(t, r, epoch)
				h := r.writer.Head(c.sid, c.ctx)
				written := r.writer.WriteHead(c.sid, c.ctx, *h.Value, h.Revision)
				collectionPass(t, collector)
				if msg, held := collectionKey(t, r, follower); held {
					t.Fatalf("the pass that could not prove the head written above the stalled source stored %s: %+v", follower, msg)
				}
				resumeHeadSource(t, r, epoch)
				r.writer.Landed(c.sid, c.ctx, written)
			}
			collectionPass(t, collector)
			msg, held := collectionKey(t, r, follower)
			if !held || len(msg.Header["KV-Operation"]) != 0 || !bytes.Equal(msg.Data, indexValue(t, c, topic, false)) {
				t.Fatalf("the follower index key the restore lost holds %+v (held %v) after the pass under the restored identity that proved its context, want it stored, built", msg, held)
			}
			headKey, err := native.ContextHeadKeySubject(c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			requireFencedAt(t, "the collector's store of the lost follower index key", headKey, headRevision(t, r, c), msg)
		})
	}
}

// An index key whose ckey names no head goes once its revision is more than 72 hours old, after the
// guard's reads of the head subject that its value names prove the subject unlisted, conditional on
// that revision. A head subject that the leader lists and cannot read deletes nothing and counts
// once on envoy_unreadable_subject_total. A registration of the context that stores the key again
// before the delete refuses the delete. A key whose value names a context of another ckey names no
// head: it is kept, logged and counted in the pass's count of such keys, and the pass succeeds.
func TestCollectionDeletesAnOrphanIndexKeyOnlyAfterTheGuardsReads(t *testing.T) {
	const topic = "notifications.test.collect.orphan.index"
	orphan := func(t *testing.T, r *rig, c, named *contextClient) (string, uint64) {
		t.Helper()
		follower, _ := indexKeysOf(t, c, topic, false)
		return follower, r.writer.WriteKey(follower, indexValue(t, named, topic, false), 0)
	}
	headOf := func(t *testing.T, c *contextClient) string {
		t.Helper()
		subject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return subject
	}
	t.Run("confirmed", func(t *testing.T) {
		seam := &guardSeam{}
		r, a, clock := guardRig(t, seam)
		c := r.contextOf(1, rigSession, 0)
		key, _ := orphan(t, r, c, c)
		clock.advance(73 * time.Hour)
		head := headOf(t, c)
		var heldAtThird bool
		third := notListedAnswer
		third.before = func() {
			msg, held := collectionKey(t, r, key)
			heldAtThird = held && len(msg.Header["KV-Operation"]) == 0
		}
		seam.arm(head, listedAnswer(head), noMessageAnswer, third)
		collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
		collectionDeleted(t, r, key, "72h")
		reads, _ := seam.readsOf("", head)
		apis := make([]string, 0, len(reads))
		for _, read := range reads {
			api, _, _ := strings.Cut(strings.TrimPrefix(read.api, "$JS.API."), ".KV_")
			apis = append(apis, api)
		}
		if !slices.Equal(apis, []string{"STREAM.INFO", "STREAM.MSG.GET", "STREAM.INFO"}) || !heldAtThird {
			t.Fatalf("the guard read the orphan's head subject %s by %v, the key held at the third read %v; want a listing, a get and a third read, a listing, before the delete", head, apis, heldAtThird)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		seam := &guardSeam{}
		r, a, clock := guardRig(t, seam)
		c := r.contextOf(1, rigSession, 0)
		key, revision := orphan(t, r, c, c)
		clock.advance(73 * time.Hour)
		seam.hold(headOf(t, c))
		before, _ := unreadableSeries(t, a.service, catchuptest.ContextRecordsStream)
		collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
		if msg := collectionPresent(t, r, key); msg.Sequence != revision {
			t.Errorf("the orphan whose head subject the leader cannot read is at %d, want it kept at %d", msg.Sequence, revision)
		}
		if after, _ := unreadableSeries(t, a.service, catchuptest.ContextRecordsStream); after != before+1 {
			t.Errorf("envoy_unreadable_subject_total{stream=%q,writer=\"catchup\"} went from %d to %d, want one more", catchuptest.ContextRecordsStream, before, after)
		}
	})
	t.Run("new_registration", func(t *testing.T) {
		seam := &guardSeam{}
		r, a, clock := guardRig(t, seam)
		c := r.contextOf(1, rigSession, 0)
		key, revision := orphan(t, r, c, c)
		clock.advance(73 * time.Hour)
		head := headOf(t, c)
		third := notListedAnswer
		third.before = func() { c.registered(topic) }
		seam.arm(head, listedAnswer(head), noMessageAnswer, third)
		collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
		msg := collectionPresent(t, r, key)
		if msg.Sequence <= revision || !bytes.Equal(msg.Data, indexValue(t, c, topic, false)) {
			t.Errorf("the index key the registration stored again holds %q at %d, want the registration's value above the orphan's %d", msg.Data, msg.Sequence, revision)
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Value == nil {
			t.Errorf("the registration left the head %+v, want its registration", h)
		}
	})
	t.Run("other_ckey", func(t *testing.T) {
		seam := &guardSeam{}
		r := newRig(t, rigConfig{})
		clock := &collectionClock{}
		lines := &logLines{}
		a := r.start("a", 0, replicaConfig{now: clock.now, logger: slog.New(slog.NewJSONHandler(lines, nil)), hooks: catchup.Hooks{GuardWriting: seam.guardWriting, GuardReads: seam.api}})
		c := r.contextOf(1, rigSession, 0)
		key, revision := orphan(t, r, c, r.contextOf(1, rigSession, 1))
		clock.advance(73 * time.Hour)
		if err := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).Pass(testnats.Context(t)); err != nil {
			t.Errorf("the pass that met an orphan naming another ckey answered %v, want it to succeed", err)
		}
		if msg := collectionPresent(t, r, key); msg.Sequence != revision {
			t.Errorf("the orphan whose value names another ckey is at %d, want it kept at %d", msg.Sequence, revision)
		}
		if reads := seam.allReads(); slices.ContainsFunc(reads, func(read guardRead) bool { return strings.Contains(read.subject, ".h.") }) {
			t.Errorf("the guard read a head subject for the orphan naming another ckey: %v", reads)
		}
		named, counted := false, 0.0
		lines.mu.Lock()
		for line := range strings.Lines(lines.buf.String()) {
			var fields map[string]any
			if json.Unmarshal([]byte(line), &fields) != nil {
				continue
			}
			switch fields["msg"] {
			case "catch-up's collection pass leaves an index key whose value names no head of its key":
				named = named || fields["key"] == key
			case "catch-up's collection pass kept index keys whose value names no head of their key":
				counted, _ = fields["keys"].(float64)
			}
		}
		lines.mu.Unlock()
		if !named || counted != 1 {
			t.Errorf("the replica logged the orphan naming another ckey %v and counted %v such keys in the pass, want it logged and counted once", named, counted)
		}
	})
}
