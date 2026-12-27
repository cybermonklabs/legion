//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func requireIndexKeyStored(t *testing.T, r *rig, c *contextClient, topic, key string, revision uint64) {
	t.Helper()
	msg := collectionPresent(t, r, key)
	if msg.Sequence <= revision || !bytes.Equal(msg.Data, indexValue(t, c, topic, false)) {
		t.Fatalf("the follower index key %s holds %q at %d, want the built value stored after %d", key, msg.Data, msg.Sequence, revision)
	}
	headKey, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	requireFencedAt(t, "the collector's store of the follower index key", headKey, headRevision(t, r, c), msg)
}

// A refused store of an index key ends the attempt on its context (R7): the follower index key of
// a followed topic holds a delete marker, and the first pass's store of it is refused once at its
// send. That pass sends no store of the key again and leaves it as it was; the next pass, under the
// same bucket identity, meets the context again and stores the key, built and fenced on the head.
func TestARefusedStoreOfAnIndexKeyEndsTheAttemptOnItsContext(t *testing.T) {
	const topic = "notifications.test.collect.refused.index"
	r := newRig(t, rigConfig{})
	var watched atomic.Pointer[string]
	var sends atomic.Int64
	var refused atomic.Bool
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketSending: func(_ context.Context, subject string, _ bool) error {
		if key := watched.Load(); key == nil || subject != "$KV."+native.ContextRecordsBucket+"."+*key {
			return nil
		}
		sends.Add(1)
		if refused.CompareAndSwap(false, true) {
			return bus.ErrWrongLastSequence
		}
		return nil
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(topic)
	follower, _ := indexKeysOf(t, c, topic, false)
	marker := markKey(t, r, follower)
	watched.Store(&follower)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	collectionPass(t, collector)
	if n := sends.Load(); n != 1 {
		t.Fatalf("the first pass sent %d stores of %s, want its one store, refused, and no other", n, follower)
	}
	if msg, held := collectionKey(t, r, follower); !held || msg.Sequence != marker {
		t.Fatalf("after its refused store the follower index key holds %+v (held %v), want the marker at %d left", msg, held, marker)
	}
	collectionPass(t, collector)
	requireIndexKeyStored(t, r, c, topic, follower, marker)
}

// A read of a needed index key that both reads answer "no message" ends the attempt on its context,
// which the next pass meets again (R7): the follower index key of a followed topic holds a delete
// marker, and through the first pass every read of it by its subject on the replica's pinned
// connection answers "no message". That pass leaves the key; the next, under the same bucket
// identity and with the leader answering again, meets the context and stores the key, built and
// fenced on the head.
func TestAnIndexKeyReadThatMissesTwiceLeavesItsContextToTheNextPass(t *testing.T) {
	const topic = "notifications.test.collect.missed.index"
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(topic)
	follower, _ := indexKeysOf(t, c, topic, false)
	marker := markKey(t, r, follower)
	subject := "$KV." + native.ContextRecordsBucket + "." + follower
	missed, put := missPinnedReads(t, a, func(read bus.StreamRead) bool { return read.Subject == subject && read.Seq == 0 })
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	collectionPass(t, collector)
	put()
	if n := missed.Load(); n < 2 {
		t.Fatalf("the first pass's reads of %s missed %d times, want a read and its read again", follower, n)
	}
	if msg, held := collectionKey(t, r, follower); !held || msg.Sequence != marker {
		t.Fatalf("after reads that missed twice the follower index key holds %+v (held %v), want the marker at %d left", msg, held, marker)
	}
	collectionPass(t, collector)
	requireIndexKeyStored(t, r, c, topic, follower, marker)
}

// The collector stores a needed key again only from bytes that are the key's own value (R7, R1): a
// followed topic's text that holds another topic, and an authority part whose bytes no longer hash
// to the context, each more than 48 hours old, are not stored again, and each stays at its revision.
func TestTheCollectorStoresAgainOnlyAKeysOwnValue(t *testing.T) {
	const topic, other = "notifications.test.collect.own.text", "notifications.test.collect.other.text"
	for _, row := range []struct {
		name  string
		wrong func(t *testing.T, r *rig, c *contextClient) string
	}{
		{"text_of_another_topic", func(t *testing.T, r *rig, c *contextClient) string {
			key := collectionTopic(t, c.ctx, topic)
			text, err := listenerwire.EncodeCatchupTopicText(other)
			if err != nil {
				t.Fatal(err)
			}
			rewriteKey(t, r, key, text)
			return key
		}},
		{"authority_part_that_does_not_hash", func(t *testing.T, r *rig, c *contextClient) string {
			key, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			part := collectionPresent(t, r, key).Data
			rewriteKey(t, r, key, append(bytes.Clone(part), ' '))
			return key
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered(topic)
			key := row.wrong(t, r, c)
			before := collectionPresent(t, r, key)
			clock.advance(49 * time.Hour)
			collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
			if after := collectionPresent(t, r, key); after.Sequence != before.Sequence {
				t.Errorf("the 49-hour-old %s holding bytes that are not its own is at %d after the pass, want it left at %d", key, after.Sequence, before.Sequence)
			}
		})
	}
}

// The collector stores index keys only of a topic that its context follows or followed (R7): a
// context registers with one topic, follows a second and unfollows it, and then unfollows a third
// that it never followed. More than 48 hours later the pass stores the left topic's follower index
// key again, built, and creates no follower index key of the topic never followed.
func TestAnUnfollowOfATopicNeverFollowedGetsNoIndexKey(t *testing.T) {
	const kept, left, never = "notifications.test.collect.touch.kept", "notifications.test.collect.touch.left", "notifications.test.collect.touch.never"
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(kept)
	c.followed(left)
	c.unfollowed(left)
	c.unfollowed(never)
	leftKey, _ := indexKeysOf(t, c, left, false)
	before := collectionPresent(t, r, leftKey)
	clock.advance(49 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
	if after := collectionPresent(t, r, leftKey); after.Sequence <= before.Sequence || !bytes.Equal(after.Data, indexValue(t, c, left, false)) {
		t.Errorf("the left topic's 49-hour-old follower index key holds %q at %d after the pass, want it stored again, built, after %d", after.Data, after.Sequence, before.Sequence)
	}
	neverKey, _ := indexKeysOf(t, c, never, false)
	if msg, held := collectionKey(t, r, neverKey); held {
		t.Errorf("the pass stored %+v under the follower index key %s of a topic the context never followed, want no such key", msg, neverKey)
	}
}

func orphansLeftLogged(lines *logLines, key string) bool {
	lines.mu.Lock()
	defer lines.mu.Unlock()
	for line := range strings.Lines(lines.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil {
			continue
		}
		cause, _ := fields["error"].(string)
		if fields["msg"] == "catch-up's collection pass leaves orphan index keys to the next pass" && strings.Contains(cause, key) {
			return true
		}
	}
	return false
}

// Each orphan index key that a pass leaves is logged with why, naming the key (R7): a pass whose
// guard reads confirm the orphan's head absent and whose delete of the orphan the full bucket
// refuses, and a pass whose guard cannot read the orphan's head subject, each keep the key at its
// revision and log the pass's leaving of the orphan index keys with an error that names it.
func TestAPassLogsEachOrphanIndexKeyItLeaves(t *testing.T) {
	const topic = "notifications.test.collect.orphan.logged"
	for _, row := range []struct {
		name  string
		leave func(seam *guardSeam, head string, refuseDelete *atomic.Bool)
	}{
		{"refused_delete", func(seam *guardSeam, head string, refuseDelete *atomic.Bool) {
			seam.arm(head, listedAnswer(head), noMessageAnswer, notListedAnswer)
			refuseDelete.Store(true)
		}},
		{"unreadable_head", func(seam *guardSeam, head string, _ *atomic.Bool) { seam.hold(head) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			seam := &guardSeam{}
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			lines := &logLines{}
			var orphan string
			var refuseDelete atomic.Bool
			a := r.start("a", 0, replicaConfig{now: clock.now, logger: slog.New(slog.NewJSONHandler(lines, nil)), hooks: catchup.Hooks{
				GuardWriting: seam.guardWriting,
				GuardReads:   seam.api,
				BucketSending: func(_ context.Context, subject string, _ bool) error {
					if refuseDelete.Load() && subject == "$KV."+native.ContextRecordsBucket+"."+orphan {
						return bus.ErrBucketFull
					}
					return nil
				},
			}})
			c := r.contextOf(1, rigSession, 0)
			orphan, _ = indexKeysOf(t, c, topic, false)
			revision := r.writer.WriteKey(orphan, indexValue(t, c, topic, false), 0)
			clock.advance(73 * time.Hour)
			head, err := native.ContextHeadKeySubject(c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			row.leave(seam, head, &refuseDelete)
			collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
			if msg := collectionPresent(t, r, orphan); msg.Sequence != revision {
				t.Errorf("the orphan the pass left is at %d, want it kept at %d", msg.Sequence, revision)
			}
			if !orphansLeftLogged(lines, orphan) {
				t.Errorf("the replica logged no leaving of orphan index keys that names %s:\n%s", orphan, lines)
			}
		})
	}
}
