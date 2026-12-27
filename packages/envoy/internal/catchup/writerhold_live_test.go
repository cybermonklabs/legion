//go:build natslive

package catchup_test

import (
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

// holdFiller is the key whose messages take each sequence below the head that the bucket's stream no
// longer holds when writerHold makes the stream again, so each message it holds keeps its sequence.
const holdFiller = "$KV." + native.ContextRecordsBucket + ".writer-hold-filler"

// writerHold is a writer hold of envoy_context_records, with a restore of the bucket, while a replica
// holds an attempt on c's context, in restoredHeadHistory's steps: every proxy of the rig's replicas is
// cut; the bucket's stream is made again from the messages it holds below the head's revision, each
// at its own sequence, so the restore ends one revision below the head, as a snapshot taken then
// would; the head's loss mark mark is written at the revision the restore reused; the bucket's
// recovery record names the restore and the next epoch's source takes the bucket's records after the
// loss mark; and every proxy is restored. A stream keeps one version of each key, so a snapshot taken
// at the hold ends at or after the head and could not end below it.
func writerHold(t *testing.T, r *rig, c *contextClient, mark listenerwire.CatchupContextLossMark) {
	t.Helper()
	ctx := testnats.Context(t)
	proxies := r.proxies()
	for _, proxy := range proxies {
		proxy.Cut()
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil {
		t.Fatalf("writer hold: the head of %s holds no value to mark lost: %+v", c.ctx, h)
	}
	previous := r.writer.ContextRecordsIdentity()
	var below []*jetstream.RawStreamMsg
	for from := uint64(1); from < h.Revision; {
		msg, err := catchup.NextBySubject(ctx, r.js, catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".>", from)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("writer hold: read the bucket from %d: %v", from, err)
		}
		if msg.Sequence >= h.Revision {
			break
		}
		below = append(below, msg)
		from = msg.Sequence + 1
	}
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	notifications := r.streamInfo(bus.Stream).Config
	epoch := nextHeadEpoch(t, notifications.Sources)
	notifications.Sources = nil
	if _, err := r.js.UpdateStream(ctx, notifications); err != nil {
		t.Fatalf("writer hold: take the source off %s: %v", bus.Stream, err)
	}
	if err := r.js.DeleteStream(ctx, catchuptest.ContextRecordsStream); err != nil {
		t.Fatalf("writer hold: delete %s: %v", catchuptest.ContextRecordsStream, err)
	}
	r.cluster.AwaitMetaApplied(t)
	stream, err := r.js.CreateStream(ctx, config)
	if err != nil {
		t.Fatalf("writer hold: make %s again: %v", catchuptest.ContextRecordsStream, err)
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
	next := uint64(1)
	for _, msg := range below {
		for ; next < msg.Sequence; next++ {
			storeBelowHead(t, r, &natsgo.Msg{Subject: holdFiller}, next)
		}
		storeBelowHead(t, r, &natsgo.Msg{Subject: msg.Subject, Header: restorableHeader(msg.Header), Data: msg.Data}, next)
		next++
	}
	for ; next < h.Revision; next++ {
		storeBelowHead(t, r, &natsgo.Msg{Subject: holdFiller}, next)
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSubject(holdFiller)); err != nil {
		t.Fatalf("writer hold: purge %s: %v", holdFiller, err)
	}
	lost := *h.Value
	lost.Lost = mark
	if revision := r.writer.WriteHead(c.sid, c.ctx, lost, 0); revision != h.Revision {
		t.Fatalf("writer hold: the loss mark of %s took revision %d, want the reused revision %d", c.ctx, revision, h.Revision)
	}
	writeBucketRecovery(t, r, previous, h.Revision-1, epoch)
	catchuptest.AttachHeadSource(t, r.cluster, epoch, h.Revision+1)
	for _, proxy := range proxies {
		proxy.Restore()
	}
}

// storeBelowHead stores msg in the bucket's stream, made again by writerHold, at seq.
func storeBelowHead(t *testing.T, r *rig, msg *natsgo.Msg, seq uint64) {
	t.Helper()
	ack, err := r.js.PublishMsg(testnats.Context(t), msg, jetstream.WithExpectStream(catchuptest.ContextRecordsStream))
	if err != nil || ack.Sequence != seq {
		t.Fatalf("writer hold: store %s again at %d: %+v, %v", msg.Subject, seq, ack, err)
	}
}

// restorableHeader is header without what binds a message to the stream that first stored it, as a
// restore of the bucket drops it (kvrecords): every Nats-Expected- header, Nats-Msg-Id and every
// Nats-Batch- header, which would make the copy a message of an atomic batch.
func restorableHeader(header map[string][]string) natsgo.Header {
	kept := natsgo.Header{}
	for name, values := range header {
		if !strings.HasPrefix(name, "Nats-Expected") && !strings.HasPrefix(name, "Nats-Batch-") && name != jetstream.MsgIDHeader {
			kept[name] = values
		}
	}
	return kept
}

// nextHeadEpoch is the epoch after the newest whose consumer ENVOY_NOTIFICATIONS sources the bucket
// through.
func nextHeadEpoch(t *testing.T, sources []*jetstream.StreamSource) uint64 {
	t.Helper()
	prefix := strings.TrimSuffix(catchuptest.HeadSourceConsumer(0), "0")
	var newest uint64
	for _, source := range sources {
		if source.Consumer == nil {
			continue
		}
		raw, ok := strings.CutPrefix(source.Consumer.Name, prefix)
		epoch, err := strconv.ParseUint(raw, 10, 64)
		if !ok || err != nil {
			t.Fatalf("writer hold: %s sources the bucket through %q, which names no epoch", bus.Stream, source.Consumer.Name)
		}
		newest = max(newest, epoch)
	}
	if newest == 0 {
		t.Fatalf("writer hold: %s sources the bucket through no epoch's consumer", bus.Stream)
	}
	return newest + 1
}

// bucketHold holds a replica's first append of envoy_context_records on its armed subject, at the
// BucketWriting hook, until the test ends the hold. The hook runs on the replica's goroutine, so it
// only tells the test, which runs the writer hold.
type bucketHold struct {
	subject atomic.Pointer[string]
	reached chan struct{}
	release chan struct{}
	ended   sync.Once
}

func newBucketHold() *bucketHold {
	return &bucketHold{reached: make(chan struct{}), release: make(chan struct{})}
}

func (h *bucketHold) arm(subject string) { h.subject.Store(&subject) }

func (h *bucketHold) writing(ctx context.Context, subject string) {
	armed := h.subject.Load()
	if armed == nil || *armed != subject || !h.subject.CompareAndSwap(armed, nil) {
		return
	}
	close(h.reached)
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

func (h *bucketHold) end() { h.ended.Do(func() { close(h.release) }) }

// holdHooks are the hooks of a replica on member whose attempt hold holds across writerHold: the
// hold at BucketWriting, and sending connections dialled straight to member, which no proxy carries
// and writerHold does not cut. A replica whose last sending connection ends serves nothing, which
// ends the context of each request it holds: with its sending connection cut, the held attempt
// would end at the cut, before the restore, and answer while its answering connection reconnects,
// which drops the answer.
func holdHooks(r *rig, member int, hold *bucketHold) catchup.Hooks {
	return catchup.Hooks{BucketWriting: hold.writing, SendingURLs: []string{r.cluster.Servers[member].URL()}}
}

// holdRun is one run of case (25k) on one replica: a context registered with alphaTopic, whose
// confirmation has landed and is the bucket's last write, and an attempt on it held at one append.
type holdRun struct {
	t    *testing.T
	r    *rig
	a    *replica
	c    *contextClient
	logs *logtest.Recorder
	hold *bucketHold
	head catchuptest.StoredHead
	held string
	// relayed is the pinned proxy's count of relayed connections just before the attempt.
	relayed int
	// logged is the replica's log records before the writer hold.
	logged int
	// The windows of each proxy's subjects: from the attempt's start, from the hold, and from the
	// held attempt's end.
	storeStart, pinnedStart, storeHold, pinnedHold int
}

func newHoldRun(t *testing.T) *holdRun {
	t.Helper()
	r := newRig(t, rigConfig{})
	logs := &logtest.Recorder{}
	hold := newBucketHold()
	a := r.start("a", 0, replicaConfig{hooks: holdHooks(r, 0, hold), logger: slog.New(logs)})
	t.Cleanup(hold.end)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	head := r.writer.Head(c.sid, c.ctx)
	r.writer.Landed(c.sid, c.ctx, head.Revision)
	if last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; last != head.Revision {
		t.Fatalf("the bucket's last write is %d, want the registration's confirmation at %d", last, head.Revision)
	}
	return &holdRun{t: t, r: r, a: a, c: c, logs: logs, hold: hold, head: head}
}

// arm holds the replica's next append on held, and marks the attempt's start.
func (h *holdRun) arm(held string) {
	h.t.Helper()
	h.a.requireProxies(h.t)
	h.held = held
	h.hold.arm(held)
	h.relayed = h.a.pinned.Relayed()
	h.storeStart, h.pinnedStart = len(h.a.subjects(h.t)), len(h.a.pinnedSubjects(h.t))
}

// writerHold waits for the attempt to reach its held append, runs writerHold under it with the loss
// mark kept, waits until the replica serves again on all its connections, and ends the hold.
func (h *holdRun) writerHold() {
	h.t.Helper()
	testwait.Receive(h.t, "the attempt to reach its append of "+h.held, h.hold.reached)
	h.storeHold, h.pinnedHold = len(h.a.subjects(h.t)), len(h.a.pinnedSubjects(h.t))
	if relayed := h.a.pinned.Relayed(); relayed != h.relayed {
		h.t.Errorf("the pinned proxy relayed %d connections just before the hold and %d just before the attempt: the replica dialled one for the attempt", relayed, h.relayed)
	}
	h.logged = len(h.logs.Records())
	writerHold(h.t, h.r, h.c, listenerwire.CatchupLostKept)
	awaitServing(h.t, h.r, h.a)
	h.hold.end()
}

// ended checks, once the held attempt has ended, that its append answered bus.ErrConnectionEnded,
// or bus.ErrUnacknowledged had it been in flight at the drop; that the head keeps its loss mark, at
// its revision, or, where retired, in the retirement that the catchup-retirements request commits
// when it is delivered again; and that the held subject was published at most once before the hold
// and at most later times after it.
func (h *holdRun) ended(later int, retired bool) {
	h.t.Helper()
	if err := catchup.FlushForTest(testnats.Context(h.t), h.a.service); err != nil {
		h.t.Fatalf("flush the replica's connections: %v", err)
	}
	if !heldWriteEnded(h.logs.Records()[h.logged:]) {
		h.t.Errorf("the replica logged no attempt that ended with %v or %v after the writer hold", bus.ErrConnectionEnded, bus.ErrUnacknowledged)
	}
	head := h.r.writer.Head(h.c.sid, h.c.ctx)
	var lost listenerwire.CatchupContextLossMark
	if head.Value != nil {
		lost = head.Value.Lost
	}
	switch {
	case lost != listenerwire.CatchupLostKept:
		h.t.Errorf("after the held attempt the head is at revision %d with lost %q, want its loss mark %q", head.Revision, lost, listenerwire.CatchupLostKept)
	case retired && (head.Revision <= h.head.Revision || head.Value.Status != listenerwire.CatchupStatusRetired):
		h.t.Errorf("after the catchup-retirements request was delivered again the head is %+v, want its retirement over the loss mark at %d", head, h.head.Revision)
	case !retired && head.Revision != h.head.Revision:
		h.t.Errorf("after the held attempt the head is at revision %d, want its loss mark at %d", head.Revision, h.head.Revision)
	}
	store, pinned := h.a.subjects(h.t), h.a.pinnedSubjects(h.t)
	before := countOf(store[h.storeStart:h.storeHold], h.held) + countOf(pinned[h.pinnedStart:h.pinnedHold], h.held)
	after := countOf(store[h.storeHold:], h.held) + countOf(pinned[h.pinnedHold:], h.held)
	if before > 1 || after > later {
		h.t.Errorf("the replica published %s %d times before the hold and %d after it, want at most once before and %d after", h.held, before, after, later)
	}
}

// next checks, once the next attempt after the restore has run, that the pinned proxy relayed one
// connection more than before the attempt: the replacement the replica dialled once the held
// connection had ended.
func (h *holdRun) next() {
	h.t.Helper()
	if relayed := h.a.pinned.Relayed(); relayed != h.relayed+1 {
		h.t.Errorf("the pinned proxy relayed %d connections after the next attempt and %d before the held one, want one replacement", relayed, h.relayed)
	}
}

// offTheReconnectingConnection checks that the held subject never crossed the replica's
// reconnecting connections.
func (h *holdRun) offTheReconnectingConnection() {
	h.t.Helper()
	if n := countOf(h.a.subjects(h.t)[h.storeStart:], h.held); n != 0 {
		h.t.Errorf("the replica published %s %d times on its reconnecting connection, want none", h.held, n)
	}
}

func countOf(subjects []string, subject string) int {
	n := 0
	for _, published := range subjects {
		if published == subject {
			n++
		}
	}
	return n
}

// heldWriteEnded reports whether one of records, as the service logs them, carries an error that is
// bus.ErrConnectionEnded, or bus.ErrUnacknowledged for a write in flight at the drop.
func heldWriteEnded(records []slog.Record) bool {
	for _, record := range records {
		ended := false
		record.Attrs(func(attr slog.Attr) bool {
			err, ok := attr.Value.Any().(error)
			ended = ok && (errors.Is(err, bus.ErrConnectionEnded) || errors.Is(err, bus.ErrUnacknowledged))
			return !ended
		})
		if ended {
			return true
		}
	}
	return false
}

// awaitServing waits until replica a holds all three of its connections again and every member of
// the cluster holds the interest of each of its endpoints, so the next request reaches it. Health
// reads only the storage and answering connections, since a closed pinned connection leaves
// readiness, so the pinned one is read from the replica's standing pinned client.
func awaitServing(t *testing.T, r *rig, a *replica) {
	t.Helper()
	testwait.Until(t, "the replica to hold its three connections again", func() (string, bool) {
		health := a.service.Health()
		pinned, err := catchup.PinnedForTest(a.service)
		standing := err == nil && pinned != nil && pinned.Connected()
		return fmt.Sprintf("health %+v, pinned client standing %t (%v)", health, standing, err), health.Status == listenerwire.HealthHealthy && standing
	})
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
}

// askRawAsync sends body on the subject of c's verb off the test's goroutine, and delivers the
// answer's body, or why there is none.
func askRawAsync(c *contextClient, verb listenerwire.CatchupVerb, body []byte) <-chan asked[[]byte] {
	c.t.Helper()
	subject, ctx := c.subject(verb), testnats.Context(c.t)
	out := make(chan asked[[]byte], 1)
	go func() {
		msg, err := c.conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			out <- asked[[]byte]{err: err}
			return
		}
		out <- asked[[]byte]{answer: msg.Data}
	}()
	return out
}

// refusedAfterTheHold fails t unless got is a context refusal refused word, with its one-second
// retry where word is unavailable.
func refusedAfterTheHold(t *testing.T, what, word string, got asked[[]byte]) {
	t.Helper()
	if got.err != nil {
		t.Fatalf("%s: %v", what, got.err)
	}
	retry := uint64(0)
	if word == native.ContextRefusalUnavailable {
		retry = listenerwire.CatchupUnavailableRetryAfterMs
	}
	if refusal, err := native.DecodeContextRefusal(got.answer); err != nil || refusal.Refused != word || refusal.RetryAfterMs != retry {
		t.Errorf("%s answered %s, want the refusal %s", what, got.answer, word)
	}
}

// A writer hold and restore of envoy_context_records while an attempt holds one append on the
// replica's pinned connection lands nothing the attempt held (case 25k): the hold falls between a
// registration's step 2 read and its commit, and between a follow's step 2 read and its commit. The
// restore ends one revision below the head the attempt read and writes its loss mark at the reused
// revision, where the held append, sent on any connection that outlived the hold, would land.
func TestAWriterHoldOnThePinnedConnectionLandsNoHeldWrite(t *testing.T) {
	t.Run("a registration's step 2", func(t *testing.T) {
		h := newHoldRun(t)
		h.arm(catchuptest.HeadKey(t, h.c.sid, h.c.ctx))
		request := h.c.registerRequest()
		answer := askRawAsync(h.c, listenerwire.CatchupVerbRegister, encode(t, request))
		h.writerHold()
		refusedAfterTheHold(t, "the held registration", native.ContextRefusalUnavailable, testwait.Receive(t, "the held registration's answer", answer))
		h.ended(0, false)
		next := h.c.registerWith(retryOf(request))
		if next.Result != nil || next.Challenge == nil && (next.Refusal == nil || next.Refusal.Refused != native.ContextRefusalUnavailable) {
			t.Errorf("the registration's next attempt over the lost head answered %+v, want its class: a challenge or unavailable, never a registration", next)
		}
		if head := h.r.writer.Head(h.c.sid, h.c.ctx); head.Revision != h.head.Revision || head.Value == nil || head.Value.Lost != listenerwire.CatchupLostKept {
			t.Errorf("the registration's next attempt moved the lost head to %+v", head)
		}
		h.next()
	})

	t.Run("a follow's step 2", func(t *testing.T) {
		h := newHoldRun(t)
		h.arm(catchuptest.HeadKey(t, h.c.sid, h.c.ctx))
		request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}
		answer := askRawAsync(h.c, listenerwire.CatchupVerbFollow, encode(t, request))
		h.writerHold()
		refusedAfterTheHold(t, "the held follow", native.ContextRefusalUnavailable, testwait.Receive(t, "the held follow's answer", answer))
		h.ended(0, false)
		request.RequestID = newRequestID()
		refusedAfterTheHold(t, "the follow's next attempt", native.ContextRefusalUnknown, testwait.Receive(t, "the next attempt's answer", askRawAsync(h.c, listenerwire.CatchupVerbFollow, encode(t, request))))
		h.next()
	})
}

// A writer hold and restore of envoy_context_records while a catchup-retirements request holds its
// commit on the replica's pinned connection lands nothing the request held (case 25k): the hold
// falls between the request's head read and its commit. The restore ends one revision below the
// head the request read and writes its loss mark at the reused revision, where the held commit,
// sent on any connection that outlived the hold, would land. The request, delivered again, commits
// a retirement over the loss mark that keeps it.
func TestAWriterHoldOnThePinnedConnectionLandsNoHeldRetirement(t *testing.T) {
	h := newHoldRun(t)
	h.arm(catchuptest.HeadKey(t, h.c.sid, h.c.ctx))
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: h.c.sid, ContextID: h.c.ctx, Term: 1, Revision: h.head.Revision}
	seq := h.r.writer.OwnerRetirementRequest(0, encode(t, request))
	h.writerHold()
	consumer, err := h.r.js.Consumer(testnats.Context(t), bus.Stream, topology.CatchupRetirementsDurable)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the redelivered retirement to be acknowledged", func() (uint64, bool) {
		info, err := consumer.Info(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= seq
	})
	h.ended(1, true)
	h.next()
}

// A writer hold and restore of envoy_context_records while an attempt holds one append on the
// replica's pinned connection lands nothing the attempt held (case 25k): the hold falls before a
// store of a follow's step 1, and before a store of a part request of a follow in parts. The
// restore ends one revision below the head the attempt read and writes its loss mark at the reused
// revision, where the held append, sent on any connection that outlived the hold, would land.
func TestAWriterHoldOnThePinnedConnectionLandsNoHeldStore(t *testing.T) {
	text, err := listenerwire.EncodeCatchupTopicText(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := native.TopicDigest(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	betaKey := func(c *contextClient) string {
		subject, err := native.ContextTopicKeySubject(c.sid, c.ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
		return subject
	}

	t.Run("a store of a follow's step 1", func(t *testing.T) {
		h := newHoldRun(t)
		h.arm(betaKey(h.c))
		request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}
		answer := askRawAsync(h.c, listenerwire.CatchupVerbFollow, encode(t, request))
		h.writerHold()
		refusedAfterTheHold(t, "the follow held in step 1", native.ContextRefusalUnavailable, testwait.Receive(t, "the held follow's answer", answer))
		h.ended(0, false)
		request.RequestID = newRequestID()
		refusedAfterTheHold(t, "the follow's next attempt", native.ContextRefusalUnknown, testwait.Receive(t, "the next attempt's answer", askRawAsync(h.c, listenerwire.CatchupVerbFollow, encode(t, request))))
		h.next()
		h.offTheReconnectingConnection()
	})

	t.Run("a part request of a follow in parts", func(t *testing.T) {
		h := newHoldRun(t)
		h.arm(betaKey(h.c))
		body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}})
		if err != nil {
			t.Fatal(err)
		}
		answer := askRawAsync(h.c, listenerwire.CatchupVerbFollow, body)
		h.writerHold()
		refusedAfterTheHold(t, "the held part request", native.ContextRefusalUnavailable, testwait.Receive(t, "the held part request's answer", answer))
		h.ended(0, false)
		refusedAfterTheHold(t, "the part request's next attempt", native.ContextRefusalUnknown, testwait.Receive(t, "the next attempt's answer", askRawAsync(h.c, listenerwire.CatchupVerbFollow, body)))
		h.next()
		h.offTheReconnectingConnection()
	})
}

// storageRead reports whether subject is a stream info, message get or direct get request on the
// bucket's stream or ENVOY_NOTIFICATIONS.
func storageRead(subject string) bool {
	for _, stream := range []string{catchuptest.ContextRecordsStream, bus.Stream} {
		for _, api := range []string{"$JS.API.STREAM.INFO.", "$JS.API.STREAM.MSG.GET.", "$JS.API.DIRECT.GET."} {
			if subject == api+stream || strings.HasPrefix(subject, api+stream+".") {
				return true
			}
		}
	}
	return false
}

// readsOnThePinnedConnectionAlone checks that the attempt's reads of the bucket's stream and
// ENVOY_NOTIFICATIONS crossed the pinned proxy, and none the reconnecting one.
func (h *holdRun) readsOnThePinnedConnectionAlone() {
	h.t.Helper()
	for _, subject := range h.a.subjects(h.t)[h.storeStart:] {
		if storageRead(subject) {
			h.t.Errorf("the replica sent %s on its reconnecting connection, want it on the pinned connection", subject)
		}
	}
	if !slices.ContainsFunc(h.a.pinnedSubjects(h.t)[h.pinnedStart:], storageRead) {
		h.t.Error("the replica read neither the bucket's stream nor ENVOY_NOTIFICATIONS on its pinned connection")
	}
}

// readerHold is a holdRun for a reader whose write the replica holds: build leaves c's head as the
// reader's state. The replica's follower of the pass records is held before its first read
// (parkFollower): its reads of ENVOY_NOTIFICATIONS on the reconnecting connection are no attempt's,
// and readsOnThePinnedConnectionAlone reads every request that connection sends.
func readerHold(t *testing.T, build func(t *testing.T, r *rig, c *contextClient)) *holdRun {
	t.Helper()
	r := newRig(t, rigConfig{})
	logs := &logtest.Recorder{}
	hold := newBucketHold()
	hooks := holdHooks(r, 0, hold)
	parked := parkFollower(t, &hooks)
	a := r.start("a", 0, replicaConfig{hooks: hooks, logger: slog.New(logs)})
	parked()
	r.cover(a)
	t.Cleanup(hold.end)
	c := r.contextOf(1, rigSession, 0)
	build(t, r, c)
	return &holdRun{t: t, r: r, a: a, c: c, logs: logs, hold: hold, head: r.writer.Head(c.sid, c.ctx)}
}

// A reader held before its write keeps the loss mark (case 25k): a tail check that classifies an
// unconfirmed registration is held at its confirmation's append on the replica's pinned connection
// while a writer hold restores the bucket one revision below the head and writes the loss mark at
// the revision the restore reused. The held write ends with its connection, the tail check answers
// unavailable, and the head keeps its loss mark; the held subject never crosses the reconnecting
// proxy, and every read of the bucket's stream and ENVOY_NOTIFICATIONS goes on the pinned
// connection. The bucket's new epoch has sourced nothing yet, so the next tail check meets a
// wildcard with no current-epoch record, answers unavailable and puts its replica's sync; once that
// sync lands, the tail check after it proves the lost head by the sync's record, classifies the lost
// head on the replica's next pinned connection and answers the unknown challenge.
func TestAReaderHeldBeforeItsWriteKeepsTheLossMark(t *testing.T) {
	t.Run("tail check", func(t *testing.T) {
		h := readerHold(t, func(t *testing.T, r *rig, c *contextClient) { unconfirmedRegistration(t, r, c) })
		h.arm(catchuptest.HeadKey(t, h.c.sid, h.c.ctx))
		answer := askRawAsync(h.c, listenerwire.CatchupVerbTail, encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()}))
		h.writerHold()
		got := testwait.Receive(t, "the held tail check's answer", answer)
		if got.err != nil {
			t.Fatal(got.err)
		}
		held, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](got.answer)
		if err != nil {
			t.Fatalf("the held tail check answered %s: %v", got.answer, err)
		}
		tailUnavailable(t, "the held tail check", held)
		h.ended(0, false)
		h.offTheReconnectingConnection()
		h.readsOnThePinnedConnectionAlone()
		tailUnavailable(t, "the next tail check over the lost head before its replica's sync lands", h.c.tailCheck())
		awaitSyncLanded(t, h.r)
		tailChallenge(t, "the next tail check over the lost head", native.ContextChallengeUnknown, h.c.tailCheck())
		h.next()
	})
}

// A merged read and a stored read on (24d)'s state, each held at its witness record's append on
// the replica's pinned connection across a writer hold, keep the loss mark as a held tail check does
// (case 25k): the held read is refused unavailable, the head keeps its loss mark, the held subject
// never crosses the reconnecting proxy and every read of the bucket's stream and
// ENVOY_NOTIFICATIONS goes on the pinned connection; the next tail check answers unavailable before
// its replica's sync lands and the unknown challenge after it, and the next read of each kind is
// refused unknown.
func TestAReadHeldBeforeItsWitnessWriteKeepsTheLossMark(t *testing.T) {
	for i, name := range []string{"merged-view witness", "stored-read witness"} {
		t.Run(name, func(t *testing.T) {
			h := readerHold(t, func(t *testing.T, r *rig, c *contextClient) { testWrittenResolution(t, r, "24d") })
			read := readersOf(t, h.r, h.r.client(1, h.c.ctx))[i]
			h.arm(catchuptest.HeadKey(t, h.c.sid, h.c.ctx))
			answer := read.start()
			h.writerHold()
			readRefused(t, "the held "+read.name, answer(), unavailableRead())
			h.ended(0, false)
			h.offTheReconnectingConnection()
			h.readsOnThePinnedConnectionAlone()
			tailUnavailable(t, "the next tail check over the lost head before its replica's sync lands", h.c.tailCheck())
			awaitSyncLanded(t, h.r)
			tailChallenge(t, "the next tail check over the lost head", native.ContextChallengeUnknown, h.c.tailCheck())
			readRefused(t, "the next "+read.name+" over the lost head", read.start()(), listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown})
			h.next()
		})
	}
}
