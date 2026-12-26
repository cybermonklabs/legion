//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A replica serves envoy_catchup_read_misses_total from its start with every reader and outcome
// pair at 0, and no other: healed and persisting for each of the six readers, and told for the
// mailbox reader alone, so the alert on persisting reads the series from before its first count.
func TestTheReadMissSeriesDeclaresEveryReaderAndOutcome(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	service := catchuptest.Start(t, cluster)

	want := map[string]int64{readMissSample(catchup.ReadMissMailbox, catchup.ReadMissTold): 0}
	for _, reader := range []catchup.ReadMissReader{catchup.ReadMissMailbox, catchup.ReadMissHead, catchup.ReadMissPage, catchup.ReadMissEnumeration, catchup.ReadMissKey, catchup.ReadMissQueue} {
		for _, outcome := range []catchup.ReadMissOutcome{catchup.ReadMissHealed, catchup.ReadMissPersisting} {
			want[readMissSample(reader, outcome)] = 0
		}
	}
	if got := readMissSeries(t, service); !maps.Equal(got, want) {
		t.Errorf("after its start the replica serves the series of %s\n%s\nwant these %d, each at 0:\n%s", catchup.ReadMissesSeries, sampleLines(got), len(want), sampleLines(want))
	}
}

// readMissSample is the sample name of envoy_catchup_read_misses_total for reader and outcome, as
// the metrics handler writes it.
func readMissSample(reader catchup.ReadMissReader, outcome catchup.ReadMissOutcome) string {
	return fmt.Sprintf("%s{reader=%q,outcome=%q}", catchup.ReadMissesSeries, reader, outcome)
}

// readMissSeries is every sample of envoy_catchup_read_misses_total that service's /metrics
// serves, by sample name.
func readMissSeries(t *testing.T, service *catchup.Service) map[string]int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	samples := map[string]int64{}
	for line := range strings.Lines(recorder.Body.String()) {
		name, value, found := strings.Cut(strings.TrimSpace(line), " ")
		if !found || !strings.HasPrefix(name, catchup.ReadMissesSeries+"{") {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the sample %s %s is no count: %v", name, value, err)
		}
		samples[name] = n
	}
	return samples
}

// readMisses is envoy_catchup_read_misses_total{reader,outcome} as service's /metrics serves it.
func readMisses(t *testing.T, service *catchup.Service, reader catchup.ReadMissReader, outcome catchup.ReadMissOutcome) int64 {
	t.Helper()
	sample := readMissSample(reader, outcome)
	n, served := readMissSeries(t, service)[sample]
	if !served {
		t.Fatalf("the metrics serve no sample %s", sample)
	}
	return n
}

// sampleLines is samples as the metrics handler writes them, one per line, in name order.
func sampleLines(samples map[string]int64) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(samples)) {
		fmt.Fprintf(&b, "%s %d\n", name, samples[name])
	}
	return b.String()
}

// keyMisses is the key reader's healed and persisting counts that service serves.
func keyMisses(t *testing.T, service *catchup.Service) (healed, persisting int64) {
	t.Helper()
	return readMisses(t, service, catchup.ReadMissKey, catchup.ReadMissHealed), readMisses(t, service, catchup.ReadMissKey, catchup.ReadMissPersisting)
}

// keySeam answers each last-by-subject read of subject in stream that replica a makes on its
// pinned and its storage connections, once armed reports true (always, where armed is nil), with
// answer, given which such read it is, counting from 1, and the leader's answer. It answers how
// many such reads it met, and the function that puts the leader's answers back.
func keySeam(t *testing.T, a *replica, stream, subject string, armed func() bool, answer func(n int64, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error)) (*atomic.Int64, func()) {
	t.Helper()
	reads := &atomic.Int64{}
	seam := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream != stream || read.Subject != subject || read.Seq != 0 || armed != nil && !armed() {
			return leader()
		}
		return answer(reads.Add(1), leader)
	}
	pinned := answerPinnedReads(t, a, seam)
	var once sync.Once
	restore := catchup.AnswerStoreReadsForTest(a.service, seam)
	put := func() {
		pinned()
		once.Do(restore)
	}
	t.Cleanup(put)
	return reads, put
}

// missFirst answers the first read "no message", as a leader that lost its quorum or a block it
// cannot load answers, and every later one from the leader.
func missFirst(n int64, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
	if n == 1 {
		return bus.SubjectMessage{}, bus.ErrNoMessage
	}
	return leader()
}

// missEvery answers every read "no message".
func missEvery(int64, func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
	return bus.SubjectMessage{}, bus.ErrNoMessage
}

// removedAtFirst takes the key out with remove at its first read, so the leader's index no longer
// lists it, and answers that read "no message"; it keeps remove's failure in failed.
func removedAtFirst(remove func() error, failed *atomic.Pointer[error]) func(int64, func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
	return func(n int64, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if n != 1 {
			return leader()
		}
		if err := remove(); err != nil {
			failed.Store(&err)
			return bus.SubjectMessage{}, err
		}
		return bus.SubjectMessage{}, bus.ErrNoMessage
	}
}

// purgeKey removes every message of subject from stream, at its leader.
func purgeKey(ctx context.Context, r *rig, stream, subject string) error {
	s, err := r.js.Stream(ctx, stream)
	if err != nil {
		return err
	}
	return s.Purge(ctx, jetstream.WithPurgeSubject(subject))
}

// positionKeyOf is the subject of the position key of context cid of session sid.
func positionKeyOf(t *testing.T, sid, cid string) string {
	t.Helper()
	subject, err := native.NativePositionKeySubject(sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// A position key that the index lists, whose read for the first watermark of a registration
// answers "no message" once, is read again: the registration takes the earlier context's watermark
// as it does with no miss, rather than accounted_seq 0, which would tell a retention gap that did
// not happen, and the read counts as healed.
func TestAFalseAbsenceOfAListedPositionKeyIsReadAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	e.registered(alphaTopic)
	mark := watermarkRow{t: t, r: r, sid: rigSession}.mark(e)
	testwait.Until(t, "the tail check's oldest-owed observation to end before injecting position misses", func() (int64, bool) {
		n, _ := catchup.OwedObservationsRunning(a.service)
		return n, n == 0
	})
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: n.ctx})
	healed, persisting := keyMisses(t, a.service)
	reads, restore := keySeam(t, a, "KV_"+native.PositionsBucket, positionKeyOf(t, rigSession, e.ctx), nil, missFirst)
	result := n.registered(alphaTopic)
	restore()
	if reads.Load() == 0 {
		t.Fatal("the registration read no position key of the earlier context")
	}
	if result.AccountedSeq != mark.TailSeq || !result.AccountedAt.Equal(mark.TailAt) {
		t.Errorf("the first watermark after one miss of the earlier context's position is %d at %s, want %d at %s, its watermark, as with no miss", result.AccountedSeq, result.AccountedAt, mark.TailSeq, mark.TailAt)
	}
	nowHealed, nowPersisting := keyMisses(t, a.service)
	if reads.Load() < 2 || nowHealed-healed != 1 || nowPersisting != persisting {
		t.Errorf("the registration read the earlier context's position key %d times, counting %d healed and %d persisting misses; want it read again after its miss, counting 1 healed",
			reads.Load(), nowHealed-healed, nowPersisting-persisting)
	}
}

// A position key that the index lists and whose read answers "no message" again on its second read
// makes the registration answer unavailable with its retry interval, and counts the miss as
// persisting.
func TestAListedKeyThatMissesTwiceAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	e.registered(alphaTopic)
	watermarkRow{t: t, r: r, sid: rigSession}.mark(e)
	testwait.Until(t, "the tail check's oldest-owed observation to end before injecting position misses", func() (int64, bool) {
		n, _ := catchup.OwedObservationsRunning(a.service)
		return n, n == 0
	})
	healed, persisting := keyMisses(t, a.service)
	reads, restore := keySeam(t, a, "KV_"+native.PositionsBucket, positionKeyOf(t, rigSession, e.ctx), nil, missEvery)
	answer, _ := n.admit(n.registerRequest(alphaTopic))
	restore()
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("the registration whose earlier context's position missed twice was answered %+v, want unavailable with retry_after_ms %d", answer, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	if reads.Load() < 2 {
		t.Errorf("the registration read the earlier context's position key %d times, want a second read", reads.Load())
	}
	nowHealed, nowPersisting := keyMisses(t, a.service)
	if nowPersisting-persisting != 1 || nowHealed != healed {
		t.Errorf("the key reader counted %d persisting and %d healed misses, want 1 persisting", nowPersisting-persisting, nowHealed-healed)
	}
}

// keyRig is the rig one row of inventory L1 runs on: one replica on a clock the row can move, and
// that replica's collection at the default ages.
type keyRig struct {
	t         *testing.T
	r         *rig
	a         *replica
	clock     *collectionClock
	collector *catchup.CollectorForTest
	made      int
	// synced is h.sync's revision once the row stored it and its record landed.
	synced uint64
}

// next is a number no earlier instance of the row took.
func (k *keyRig) next() int {
	k.made++
	return k.made
}

// keyInstance is one fresh state of a row: the key its reader reads, from when (always where
// armed is nil), and the reader's answer.
type keyInstance struct {
	stream, subject string
	armed           func() bool
	read            func(ctx context.Context) (string, error)
}

// keyRow is one row of inventory L1: a reader that acts on "no message" for a key or a single
// subject, and the answer it gives where the key leaves the leader's index between the
// index's listing and its read.
type keyRow struct {
	name     string
	instance func(t *testing.T, k *keyRig) keyInstance
	unlisted string
	// remove takes the instance's key out of the leader's index; nil purges its subject.
	remove func(ctx context.Context, k *keyRig, i keyInstance) error
	// endless, for a reader that reads the key again until it reads, which only its context ends,
	// is the bound within which its third read must follow two misses: the wait of the request it
	// serves before that request answers unavailable.
	endless time.Duration
}

// keyAnswer is what a reader's request or pass answers for its read: answer, or the refusal err
// makes, unavailable for an error no refusal names.
func keyAnswer(answer string, err error) string {
	if err != nil {
		return "refused " + catchup.ContextRefusalForTest("", err).Refused
	}
	return answer
}

// keyState is what subject in stream holds at its leader: a value, a delete or purge marker, or
// no message.
func keyState(t *testing.T, r *rig, stream, subject string) string {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), stream, subject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return "none"
	case err != nil:
		t.Fatalf("read %s of %s: %v", subject, stream, err)
	case headerValueOf(msg.Header, "KV-Operation") != "":
		return "marker"
	}
	return "value"
}

// topicKeyOf is the key, and the subject, of the text of topic of context cid of session sid.
func topicKeyOf(t *testing.T, sid, cid, topic string) (string, string) {
	t.Helper()
	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.ContextTopicKey(sid, cid, digest)
	if err != nil {
		t.Fatal(err)
	}
	return key, "$KV." + native.ContextRecordsBucket + "." + key
}

// transferInstance is a moved session of its own with an open transfer key that follows
// transferFollowed, whose move stands in the session's chain at the key's own place, so the transfer
// gate admits its registration as an activation; subject is the key's subject in the bucket's
// stream, given the session and the transfer id.
func transferInstance(t *testing.T, k *keyRig, subject func(sid, transferID string) string) keyInstance {
	sid := fmt.Sprintf("ses_keyread_transfer_%d", k.next())
	transferID := id.New()
	g := &gate{t: t, r: k.r, sid: sid, keyState: native.TransferOpen}
	key := g.put(g.key(native.TransferOpen, transferID, ""))
	return keyInstance{stream: "KV_" + native.TransfersBucket, subject: subject(sid, transferID), read: func(ctx context.Context) (string, error) {
		followed, err := catchup.AdmitTransferForTest(ctx, k.a.service, sid, transferID, key.Commit.Transition.Place)
		return "activation of " + strings.Join(followed, " "), err
	}}
}

// registeredInstance is a context of its own registered to follow topics.
func registeredInstance(t *testing.T, k *keyRig, topics ...string) *contextClient {
	t.Helper()
	c := k.r.contextOf(1, rigSession, k.next())
	c.registered(topics...)
	return c
}

// retiredInstance is a context of its own, registered with no topic and retired more than 72 hours
// ago by the replica's clock, through the first three steps of a pass of its own: its keys are its
// head and one authority part.
func retiredInstance(t *testing.T, k *keyRig) (*contextClient, *catchup.CollectionPassForTest, string) {
	t.Helper()
	c := registeredInstance(t, k)
	c.retired()
	k.clock.advance(73 * time.Hour)
	authority, err := native.ContextAuthorityKeySubject(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	return c, collectionAttempt(t, k.collector, c.ctx), authority
}

// syncedInstance is h.sync, stored by the row once with its record landed in ENVOY_NOTIFICATIONS.
func syncedInstance(t *testing.T, k *keyRig) {
	t.Helper()
	if k.synced != 0 {
		return
	}
	revision := k.r.writer.WriteKey(native.ContextSyncKey, encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()}), 0)
	testwait.Until(t, "h.sync's record to land", func() (uint64, bool) {
		seq, err := catchup.SyncLandedForTest(testnats.Context(t), k.a.service, revision)
		return seq, err == nil && seq != 0
	})
	k.synced = revision
}

// keyRows are the rows of inventory L1, each with the answer it states for a key the index does
// not list.
var keyRows = []keyRow{
	{name: "position", unlisted: "no watermark", instance: func(t *testing.T, k *keyRig) keyInstance {
		cid := newContext()
		k.r.writer.Position(rigSession, cid, native.NativePosition{MailboxStreamID: k.r.writer.MailboxIdentity(), AccountedSeq: 1, AccountedAt: time.Now()})
		return keyInstance{stream: "KV_" + native.PositionsBucket, subject: positionKeyOf(t, rigSession, cid), read: func(ctx context.Context) (string, error) {
			position, held, err := catchup.PositionForTest(ctx, k.a.service, rigSession, cid)
			if !held {
				return "no watermark", err
			}
			return fmt.Sprintf("watermark %d", position.AccountedSeq), err
		}}
	}},
	{name: "transfer key", unlisted: "refused " + native.ContextRefusalTransferPending, instance: func(t *testing.T, k *keyRig) keyInstance {
		return transferInstance(t, k, func(sid, _ string) string {
			subject, err := native.TransferKeySubject(sid)
			if err != nil {
				t.Fatal(err)
			}
			return subject
		})
	}},
	{name: "transfer topic key", unlisted: "refused " + native.ContextRefusalUnavailable, instance: func(t *testing.T, k *keyRig) keyInstance {
		return transferInstance(t, k, func(sid, transferID string) string {
			digest, err := native.TopicDigest(gammaTopic)
			if err != nil {
				t.Fatal(err)
			}
			subject, err := native.TransferTopicKeySubject(sid, transferID, digest)
			if err != nil {
				t.Fatal(err)
			}
			return subject
		})
	}, remove: func(ctx context.Context, k *keyRig, i keyInstance) error {
		transfers, err := k.r.js.Stream(ctx, i.stream)
		if err != nil {
			return err
		}
		info, err := transfers.Info(ctx)
		if err != nil {
			return err
		}
		if err := k.r.js.DeleteStream(ctx, info.Config.Name); err != nil {
			return err
		}
		made, err := k.r.js.CreateStream(ctx, info.Config)
		if err != nil {
			return err
		}
		// The read again then fails by the rule and not for want of a leader of the new stream.
		for {
			if _, err := made.Info(ctx); err == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}},
	{name: "generation key", unlisted: "no generation_seen", instance: func(t *testing.T, k *keyRig) keyInstance {
		key, err := listenerwire.CatchupGenerationKey(k.r.writer.ContextRecordsIdentity())
		if err != nil {
			t.Fatal(err)
		}
		subject := "$KV." + native.ContextRecordsBucket + "." + key
		if keyState(t, k.r, catchuptest.ContextRecordsStream, subject) != "value" {
			if _, err := k.collector.Scan(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
		}
		return keyInstance{stream: catchuptest.ContextRecordsStream, subject: subject, read: func(ctx context.Context) (string, error) {
			seen, err := catchup.GenerationSeenForTest(ctx, k.a.service)
			if seen.IsZero() {
				return "no generation_seen", err
			}
			return "generation_seen", err
		}}
	}},
	{name: "text of the registration in force", unlisted: "refused " + native.ContextRefusalUnavailable, instance: func(t *testing.T, k *keyRig) keyInstance {
		c := registeredInstance(t, k, alphaTopic)
		_, subject := topicKeyOf(t, c.sid, c.ctx, alphaTopic)
		return registrationInstance(k, c, subject)
	}},
	{name: "authority part of the registration in force", unlisted: "refused " + native.ContextRefusalUnavailable, instance: func(t *testing.T, k *keyRig) keyInstance {
		c := registeredInstance(t, k, alphaTopic)
		subject, err := native.ContextAuthorityKeySubject(c.sid, c.ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		return registrationInstance(k, c, subject)
	}},
	{name: "manifest text", unlisted: "refused " + native.ContextRefusalTextMissing, instance: func(t *testing.T, k *keyRig) keyInstance {
		return manifestInstance(t, k, func(c *contextClient, _ string) string {
			_, subject := topicKeyOf(t, c.sid, c.ctx, alphaTopic)
			return subject
		})
	}},
	{name: "staged part", unlisted: "refused " + native.ContextRefusalAuthorityMissing, instance: func(t *testing.T, k *keyRig) keyInstance {
		return manifestInstance(t, k, func(c *contextClient, change string) string {
			subject, err := native.ContextStagedKeySubject(c.sid, c.ctx, change, 0)
			if err != nil {
				t.Fatal(err)
			}
			return subject
		})
	}},
	{name: "predecessor progress", unlisted: "no progress", instance: func(t *testing.T, k *keyRig) keyInstance {
		const pred = "ses_keyread_predecessor"
		cid := newContext()
		identity := k.r.writer.MailboxIdentity()
		key, err := native.PredecessorProgressKey(rigSession, cid, pred)
		if err != nil {
			t.Fatal(err)
		}
		positions, err := k.r.js.KeyValue(testnats.Context(t), native.PositionsBucket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := positions.Put(testnats.Context(t), key, encode(t, listenerwire.CatchupPredecessorProgress{MailboxStreamID: identity})); err != nil {
			t.Fatal(err)
		}
		subject, err := native.PredecessorProgressKeySubject(rigSession, cid, pred)
		if err != nil {
			t.Fatal(err)
		}
		return keyInstance{stream: "KV_" + native.PositionsBucket, subject: subject, read: func(ctx context.Context) (string, error) {
			_, empty, err := catchup.ReadProgressForTest(ctx, k.a.service, rigSession, cid, pred, identity)
			if empty {
				return "no progress", err
			}
			return "progress", err
		}}
	}},
	{name: "head key", unlisted: "no head", instance: func(t *testing.T, k *keyRig) keyInstance {
		c := registeredInstance(t, k)
		subject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return keyInstance{stream: catchuptest.ContextRecordsStream, subject: subject, read: func(ctx context.Context) (string, error) {
			revision, err := catchup.ReadHeadForTest(ctx, k.a.service, c.sid, c.ctx)
			if revision == 0 {
				return "no head", err
			}
			return "head", err
		}}
	}},
	{name: "a key before its fenced store", unlisted: "stored", instance: func(t *testing.T, k *keyRig) keyInstance {
		c := registeredInstance(t, k, alphaTopic)
		key, subject := topicKeyOf(t, c.sid, c.ctx, alphaTopic)
		return keyInstance{stream: catchuptest.ContextRecordsStream, subject: subject, read: func(ctx context.Context) (string, error) {
			before := k.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			err := catchup.EnsureKeyForTest(ctx, k.a.service, c.sid, c.ctx, key, []byte(alphaTopic))
			if k.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq != before {
				return "stored", err
			}
			return "left", err
		}}
	}},
	{name: "collector read of a chosen key", unlisted: "authority part none", instance: func(t *testing.T, k *keyRig) keyInstance {
		_, attempt, authority := retiredInstance(t, k)
		return keyInstance{stream: catchuptest.ContextRecordsStream, subject: authority, read: func(ctx context.Context) (string, error) {
			err := attempt.Collect(ctx)
			return "authority part " + keyState(t, k.r, catchuptest.ContextRecordsStream, authority), err
		}}
	}},
	{name: "collector read-back of its delete", unlisted: "collected", instance: func(t *testing.T, k *keyRig) keyInstance {
		_, attempt, authority := retiredInstance(t, k)
		// The collection record takes the bucket's next sequence and the authority part's marker,
		// the context's one delete, the one after it.
		ack := k.a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, k.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+2)
		t.Cleanup(ack.Release)
		armed := func() bool {
			select {
			case <-ack.Held():
				return true
			default:
				return false
			}
		}
		return keyInstance{stream: catchuptest.ContextRecordsStream, subject: authority, armed: armed, read: func(ctx context.Context) (string, error) {
			return "collected", attempt.Collect(ctx)
		}}
	}},
	{name: "collector read of each key before the head goes", unlisted: "head kept", instance: func(t *testing.T, k *keyRig) keyInstance {
		c, attempt, authority := retiredInstance(t, k)
		if err := attempt.Collect(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		k.r.writer.Landed(c.sid, c.ctx, k.r.writer.Head(c.sid, c.ctx).Revision)
		return keyInstance{stream: catchuptest.ContextRecordsStream, subject: authority, read: func(ctx context.Context) (string, error) {
			err := attempt.DeleteHeads(ctx)
			if k.r.writer.Head(c.sid, c.ctx).Marker {
				return "head deleted", err
			}
			return "head kept", err
		}}
	}},
	{name: "h.sync newest record", unlisted: "no anchor", instance: func(t *testing.T, k *keyRig) keyInstance {
		syncedInstance(t, k)
		return keyInstance{stream: bus.Stream, subject: native.ContextSyncSubject, read: func(ctx context.Context) (string, error) {
			seq, err := catchup.SyncLandedForTest(ctx, k.a.service, k.synced)
			if seq == 0 {
				return "no anchor", err
			}
			return "anchored", err
		}}
	}},
	{name: "h.sync key", unlisted: "no sync", instance: func(t *testing.T, k *keyRig) keyInstance {
		syncedInstance(t, k)
		return keyInstance{stream: catchuptest.ContextRecordsStream, subject: native.ContextSyncKeySubject, read: func(ctx context.Context) (string, error) {
			revision, err := catchup.SyncKeyForTest(ctx, k.a.service)
			if revision == 0 {
				return "no sync", err
			}
			return "sync", err
		}}
	}},
	{name: "dead letter notice subject", unlisted: "published", endless: catchup.DeadLetterOperationWait, instance: func(t *testing.T, k *keyRig) keyInstance {
		if keyState(t, k.r, bus.Stream, letterNotice) == "none" {
			k.r.writer.Notification(letterNotice, []byte("a message the notice subject held before"))
		}
		cid := newContext()
		mailbox, err := native.SessionMailboxSubject(rigSession, cid)
		if err != nil {
			t.Fatal(err)
		}
		seq, digest := k.r.letterCopy(cid, "", fmt.Sprintf("refused message %d", k.next()))
		record := listenerwire.CatchupDeadLetterRecord{
			RecipientSessionID: rigSession,
			RecipientContextID: cid,
			MailboxStreamID:    k.r.writer.MailboxIdentity(),
			MailboxSubject:     mailbox,
			MailboxSeq:         seq,
			PublicationDigest:  digest,
			OriginSubject:      contracts.AgentSubject(catchuptest.CopyProject, rigSession),
			OriginProject:      catchuptest.CopyProject,
			Reason:             letterReason,
			NoticeSubject:      letterNotice,
			NoticeNonce:        id.New(),
		}
		return keyInstance{stream: bus.Stream, subject: letterNotice, read: func(ctx context.Context) (string, error) {
			published, err := catchup.PublishNoticeForTest(ctx, k.a.service, record, "")
			if !published {
				return "not published", err
			}
			return "published", err
		}}
	}},
}

// registrationInstance is the read of the registration in force of c, whose key subject the row
// reads.
func registrationInstance(k *keyRig, c *contextClient, subject string) keyInstance {
	return keyInstance{stream: catchuptest.ContextRecordsStream, subject: subject, read: func(ctx context.Context) (string, error) {
		topics, scope, err := catchup.RegistrationForTest(ctx, k.a.service, c.sid, c.ctx)
		return fmt.Sprintf("topics %v scope %s", topics, scope), err
	}}
}

// manifestInstance is a context of its own whose registration in parts staged its authority parts
// and the text of alphaTopic, and the read of its manifest; subject is the row's key, given the
// context and the change.
func manifestInstance(t *testing.T, k *keyRig, subject func(c *contextClient, change string) string) keyInstance {
	t.Helper()
	c := k.r.contextOf(1, rigSession, k.next())
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.authority)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := native.TopicDigest(alphaTopic)
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	items := []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(alphaTopic)}}
	for n, part := range parts {
		items = append(items, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
	}
	collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: items})
	manifest := native.ContextManifest{Change: change, Kind: native.ContextChangeRegistration, Parts: uint64(len(parts)), Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}}
	return keyInstance{stream: catchuptest.ContextRecordsStream, subject: subject(c, change), read: func(ctx context.Context) (string, error) {
		scope, topics, err := catchup.ManifestRequestForTest(ctx, k.a.service, c.sid, c.ctx, manifest)
		return fmt.Sprintf("scope %s topics %v", scope, topics), err
	}}
}

func TestEveryKeyReaderChecksTheIndexOnAMissPart1Of7(t *testing.T) {
	everyKeyReaderChecksTheIndex(t, 1, 7)
}

func TestEveryKeyReaderChecksTheIndexOnAMissPart2Of7(t *testing.T) {
	everyKeyReaderChecksTheIndex(t, 2, 7)
}

func TestEveryKeyReaderChecksTheIndexOnAMissPart3Of7(t *testing.T) {
	everyKeyReaderChecksTheIndex(t, 3, 7)
}

func TestEveryKeyReaderChecksTheIndexOnAMissPart4Of7(t *testing.T) {
	everyKeyReaderChecksTheIndex(t, 4, 7)
}

func TestEveryKeyReaderChecksTheIndexOnAMissPart5Of7(t *testing.T) {
	everyKeyReaderChecksTheIndex(t, 5, 7)
}

func TestEveryKeyReaderChecksTheIndexOnAMissPart6Of7(t *testing.T) {
	everyKeyReaderChecksTheIndex(t, 6, 7)
}

func TestEveryKeyReaderChecksTheIndexOnAMissPart7Of7(t *testing.T) {
	everyKeyReaderChecksTheIndex(t, 7, 7)
}

// Each reader of inventory L1 checks the leader's index when its read of a key answers "no
// message", each row on a rig of its own and each case on a fresh state of the row: a key the index
// lists that misses once is read again and answers as with no miss, counting key/healed; one that
// misses on both reads answers unavailable, counting key/persisting; and a key that leaves the
// index between the listing and the read answers what L1 states for its row, counting nothing.
func everyKeyReaderChecksTheIndex(t *testing.T, part, parts int) {
	for i, row := range keyRows {
		if i%parts != part-1 {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			k := &keyRig{t: t, r: r, clock: clock}
			k.a = r.start("a", 0, replicaConfig{now: clock.now})
			k.collector = catchup.NewCollectorForTest(k.a.service, catchup.CollectionAges{})
			s := k.a.service

			base := row.instance(t, k)
			want := keyAnswer(base.read(testwait.Context(t)))
			if strings.HasPrefix(want, "refused") {
				t.Fatalf("the row's read with no seam answered %s", want)
			}

			once := row.instance(t, k)
			healed, persisting := keyMisses(t, s)
			reads, restore := keySeam(t, k.a, once.stream, once.subject, once.armed, missFirst)
			got := keyAnswer(once.read(testwait.Context(t)))
			restore()
			nowHealed, nowPersisting := keyMisses(t, s)
			if got != want || reads.Load() < 2 || nowHealed-healed != 1 || nowPersisting != persisting {
				t.Errorf("one miss of %s answered %q after %d reads, counting %d healed and %d persisting; want %q, as with no miss, after a read again, counting 1 healed",
					once.subject, got, reads.Load(), nowHealed-healed, nowPersisting-persisting, want)
			}

			twice := row.instance(t, k)
			healed, persisting = keyMisses(t, s)
			if row.endless != 0 {
				// The reader's third read follows its persisting miss; it ends the reader there.
				ctx, cancel := context.WithTimeout(testwait.Context(t), row.endless)
				_, restore = keySeam(t, k.a, twice.stream, twice.subject, twice.armed, func(n int64, _ func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
					if n > 2 {
						cancel()
					}
					return bus.SubjectMessage{}, bus.ErrNoMessage
				})
				_, err := twice.read(ctx)
				cancel()
				if !errors.Is(err, context.Canceled) {
					t.Errorf("the reader of %s whose every read missed ended with %v, want it reading again within %s after its second miss", twice.subject, err, row.endless)
				}
			} else {
				_, restore = keySeam(t, k.a, twice.stream, twice.subject, twice.armed, missEvery)
				_, err := twice.read(testwait.Context(t))
				if !catchup.ReadMissPersistingForTest(err) || keyAnswer("", err) != "refused "+native.ContextRefusalUnavailable {
					t.Errorf("two misses of %s answered %v, want unavailable on a persisting miss", twice.subject, err)
				}
			}
			restore()
			if nowHealed, nowPersisting := keyMisses(t, s); nowPersisting-persisting != 1 || nowHealed != healed {
				t.Errorf("two misses of %s counted %d persisting and %d healed misses, want 1 persisting", twice.subject, nowPersisting-persisting, nowHealed-healed)
			}

			gone := row.instance(t, k)
			healed, persisting = keyMisses(t, s)
			remove := row.remove
			if remove == nil {
				remove = func(ctx context.Context, k *keyRig, i keyInstance) error {
					return purgeKey(ctx, k.r, i.stream, i.subject)
				}
			}
			var failed atomic.Pointer[error]
			ctx := testwait.Context(t)
			reads, restore = keySeam(t, k.a, gone.stream, gone.subject, gone.armed, removedAtFirst(func() error { return remove(ctx, k, gone) }, &failed))
			got = keyAnswer(gone.read(ctx))
			restore()
			if err := failed.Load(); err != nil {
				t.Fatalf("take %s out of the index: %v", gone.subject, *err)
			}
			nowHealed, nowPersisting = keyMisses(t, s)
			if reads.Load() == 0 || got != row.unlisted || nowHealed != healed || nowPersisting != persisting {
				t.Errorf("%s, taken out of the index at its read, answered %q after %d reads, counting %d healed and %d persisting; want %q, counting none",
					gone.subject, got, reads.Load(), nowHealed-healed, nowPersisting-persisting, row.unlisted)
			}
		})
	}
}
