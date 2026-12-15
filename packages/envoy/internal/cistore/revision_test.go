package cistore

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// updateRevisionFixture rewrites revisionFixture from the revisions
// TestEachChangeOfARecordPublishesOneRevision's loop publishes and Dispatch's durable acknowledges.
var updateRevisionFixture = flag.Bool("update-revisions", false, "rewrite testdata/revisions/queued-in-progress-completed.json from the revision loop")

// revisionFixture is the recorded revisions of one head's queued, in-progress and completed check
// run, each as the revisions stream delivered it to Dispatch's durable: its subject, message id,
// stream sequence and text.
const revisionFixture = "testdata/revisions/queued-in-progress-completed.json"

// revisionRig is a listener's store and Dispatch's writer on one CI bucket and one evidence bucket,
// which the test makes as D16 reviews it (evidenceBucketConfig), and the logs of both.
type revisionRig struct {
	conn     *natsgo.Conn
	js       jetstream.JetStream
	evidence jetstream.KeyValue
	handle   bus.KeyValue
	store    *Store
	writer   *Writer
	logs     *logtest.Buffer
}

// evidenceBucketConfig is the evidence bucket as D16 reviews it, for a test: history one and discard
// new (every bucket nats.go makes discards new), on one copy in memory.
func evidenceBucketConfig() jetstream.KeyValueConfig {
	return jetstream.KeyValueConfig{Bucket: cievidence.EvidenceBucketName, History: 1, Storage: jetstream.MemoryStorage}
}

// newRevisionRig makes the rig on the package's shared server, in the account testnats hands t.
func newRevisionRig(t *testing.T, bucket jetstream.KeyValueConfig, options ...Option) *revisionRig {
	t.Helper()
	conn, closeConn := connectNATS(t)
	t.Cleanup(closeConn)
	return newRevisionRigOn(t, conn, bucket, options...)
}

// newRevisionRigOn makes the rig on conn.
func newRevisionRigOn(t *testing.T, conn *natsgo.Conn, bucket jetstream.KeyValueConfig, options ...Option) *revisionRig {
	t.Helper()
	r := &revisionRig{conn: conn, logs: &logtest.Buffer{}}
	var err error
	if r.js, err = jetstream.New(conn); err != nil {
		t.Fatal(err)
	}
	if r.evidence, err = r.js.CreateKeyValue(t.Context(), bucket); err != nil {
		t.Fatalf("make the evidence bucket: %v", err)
	}
	legacy, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.handle, err = bus.OpenKeyValue(t.Context(), conn, legacy, cievidence.EvidenceBucketName); err != nil {
		t.Fatalf("open the evidence bucket: %v", err)
	}
	r.store = r.reopen(t, options...)
	r.writer = dispatchWriter(t, conn, WithWriterEvidenceBucket(r.handle))
	r.writer.store.logger = logging.NewWithWriter("writer", r.logs)
	return r
}

// reopen is a listener's store of the rig's buckets as a process started again opens it.
func (r *revisionRig) reopen(t *testing.T, options ...Option) *Store {
	t.Helper()
	store := openStore(t, r.conn, append([]Option{WithEvidenceBucket(r.handle)}, options...)...)
	store.logger = logging.NewWithWriter("test", r.logs)
	return store
}

// revisionStreamConfig is the revisions stream as the hub declares it, for a test: its subjects,
// interest retention, discard new, a two-minute duplicate window, and a byte limit small for a test.
func revisionStreamConfig() jetstream.StreamConfig {
	return jetstream.StreamConfig{Name: cievidence.RevisionsStream, Subjects: []string{cievidence.RevisionsSubjects},
		Retention: jetstream.InterestPolicy, Discard: jetstream.DiscardNew, Duplicates: 2 * time.Minute, MaxBytes: 8 << 20,
		Storage: jetstream.MemoryStorage}
}

// makeStream makes the revisions stream, its declared settings edited by edit where it is not nil.
func (r *revisionRig) makeStream(t *testing.T, edit func(*jetstream.StreamConfig)) jetstream.Stream {
	t.Helper()
	config := revisionStreamConfig()
	if edit != nil {
		edit(&config)
	}
	stream, err := r.js.CreateStream(t.Context(), config)
	if err != nil {
		t.Fatalf("make the revisions stream: %v", err)
	}
	return stream
}

// durableConfig is Dispatch's durable on the revisions stream, which holds each revision until it
// acks it.
func durableConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{Durable: cievidence.DispatchDurable, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: cievidence.RevisionsSubjects}
}

// durable makes Dispatch's durable on the revisions stream (durableConfig).
func (r *revisionRig) durable(t *testing.T) jetstream.Consumer {
	t.Helper()
	consumer, err := r.js.CreateOrUpdateConsumer(t.Context(), cievidence.RevisionsStream, durableConfig())
	if err != nil {
		t.Fatalf("make Dispatch's durable: %v", err)
	}
	return consumer
}

// remakeStream deletes the revisions stream, and Dispatch's durable with it, and makes it again with
// no consumer and the duplicate window window, as a hub's topology makes it before Dispatch makes
// its durable. A loop's hook may call it, so it fails t without ending the test.
func (r *revisionRig) remakeStream(t *testing.T, window time.Duration) {
	ctx := testwait.Context(t)
	if err := r.js.DeleteStream(ctx, cievidence.RevisionsStream); err != nil {
		t.Errorf("delete the revisions stream: %v", err)
		return
	}
	config := revisionStreamConfig()
	config.Duplicates = window
	if _, err := r.js.CreateStream(ctx, config); err != nil {
		t.Errorf("make the revisions stream again: %v", err)
	}
}

// makeDurable makes Dispatch's durable as durable does, failing t without ending the test, for a
// loop's hook.
func (r *revisionRig) makeDurable(t *testing.T) {
	if _, err := r.js.CreateOrUpdateConsumer(testwait.Context(t), cievidence.RevisionsStream, durableConfig()); err != nil {
		t.Errorf("make Dispatch's durable: %v", err)
	}
}

// receivedRevision is one revision the durable took: its subject, message id, stream sequence,
// text, the exact bytes the stream holds (its JSON compressed, which a fixture writes in base64),
// the JSON that text decompresses to, for a reader of the fixture, and the revision
// cievidence.DecodeRevision reads of it.
type receivedRevision struct {
	Subject  string              `json:"subject"`
	MsgID    string              `json:"msg_id"`
	Stream   uint64              `json:"stream_seq"`
	Data     []byte              `json:"data"`
	Decoded  string              `json:"decoded"`
	revision cievidence.Revision `json:"-"`
}

// receive takes the next n messages of consumer, each a revision, and acknowledges each once the
// stream has answered the acknowledgement, with a waiting pull bounded by the test's deadline.
func (r *revisionRig) receive(t *testing.T, consumer jetstream.Consumer, n int) []receivedRevision {
	t.Helper()
	var got []receivedRevision
	for _, msg := range take(t, consumer, n) {
		revision, err := cievidence.DecodeRevision(msg.Subject(), msg.Data())
		if err != nil {
			t.Fatalf("the durable took a message that is no revision: %v", err)
		}
		decoded, err := inflateValue(msg.Data())
		if err != nil {
			t.Fatalf("the revision on %s does not decompress: %v", msg.Subject(), err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, receivedRevision{Subject: msg.Subject(), MsgID: msg.Headers().Get(jetstream.MsgIDHeader), Stream: meta.Sequence.Stream,
			Data: bytes.Clone(msg.Data()), Decoded: string(decoded), revision: revision})
	}
	return got
}

// take takes the next n messages of consumer and acknowledges each, waiting for the stream's answer.
func take(t *testing.T, consumer jetstream.Consumer, n int) []jetstream.Msg {
	t.Helper()
	var got []jetstream.Msg
	for len(got) < n {
		batch, err := consumer.Fetch(n-len(got), jetstream.FetchContext(testwait.Context(t)))
		if err != nil {
			t.Fatalf("pull the durable: %v", err)
		}
		for msg := range batch.Messages() {
			if err := msg.DoubleAck(testwait.Context(t)); err != nil {
				t.Fatalf("acknowledge %s: %v", msg.Subject(), err)
			}
			got = append(got, msg)
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("pull the durable: %v", err)
		}
	}
	return got
}

// startLoop starts a revision loop of the rig's store and answers it and the func that stops it,
// which runs once and returns once the loop is done; the test's end stops it too.
func (r *revisionRig) startLoop(t *testing.T, store *Store, config RevisionLoopConfig) (*RevisionLoop, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	loop, err := StartRevisionLoop(ctx, store, config)
	if err != nil {
		cancel()
		t.Fatalf("start the revision loop: %v", err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			testwait.Receive(t, "the revision loop to stop", loop.Done())
		})
	}
	t.Cleanup(stop)
	return loop, stop
}

// snapshot is head's state as the head fence reads it.
func (r *revisionRig) snapshot(t *testing.T, head cievidence.Head) *headSnapshot {
	t.Helper()
	snap, err := r.store.readHead(testwait.Context(t), head)
	if err != nil {
		t.Fatalf("read the state of %s: %v", head, err)
	}
	return &snap
}

// awaitSnapshot waits for head's state to hold, and answers it.
func (r *revisionRig) awaitSnapshot(t *testing.T, head cievidence.Head, what string, holds func(headSnapshot) bool) headSnapshot {
	t.Helper()
	return testwait.Until(t, what, func() (headSnapshot, bool) {
		snap, err := r.store.readHead(testwait.Context(t), head)
		return snap, err == nil && holds(snap)
	})
}

// storedSource is head's newest source series as the evidence bucket's stream holds it: its stored
// message and its parts as stored (sourceParts), the record and the sending state compressed and the
// kept and first-send texts as sent.
func (r *revisionRig) storedSource(t *testing.T, head cievidence.Head) (*jetstream.RawStreamMsg, sourceFrame) {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), evidenceStream)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := stream.GetLastMsgForSubject(t.Context(), evidenceSubject(head, sourceKeyPrefix+">"))
	if err != nil {
		t.Fatalf("read the stored source series of %s: %v", head, err)
	}
	frame, err := sourceParts(msg.Data)
	if err != nil {
		t.Fatalf("the stored source series of %s: %v", head, err)
	}
	return msg, frame
}

// streamLastSeq is the revisions stream's last sequence: how many revisions it stored.
func (r *revisionRig) streamLastSeq(t *testing.T) uint64 {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), cievidence.RevisionsStream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

// loggedLines is each JSON line of logs whose message is msg.
func loggedLines(logs *logtest.Buffer, msg string) []map[string]any {
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == msg {
			lines = append(lines, entry)
		}
	}
	return lines
}

// capturedRunAt is capturedEvidenceRun at status: queued and in progress with no conclusion and no
// completion time, completed as captured.
func capturedRunAt(t *testing.T, status string) contracts.CIObservation {
	t.Helper()
	o := capturedEvidenceRun(t)
	if status != "completed" {
		o.Status, o.Conclusion, o.CompletedAt = status, "", ""
	}
	return o
}

// sentRevision is one publish the loop made through a revisionsHandle: its subject, message id and
// text.
type sentRevision struct {
	subject, id string
	data        []byte
}

// revisionsHandle is the revisions stream's handle as a loop takes it, with the test's hand on each
// publish: before runs ahead of each, numbered from 1, and an error it returns answers the publish,
// which then reaches no stream; after runs once the stream acknowledged a publish, and an error it
// returns stands in for that acknowledgement, which is then lost. Each publish before lets through
// is kept as it goes to the stream, since a consumer can deliver it before the stream's
// acknowledgement returns; its message id, which the stream's handle writes into its header, is
// kept once the stream answers.
type revisionsHandle struct {
	jetstream.JetStream
	mu     sync.Mutex
	n      int
	reads  int
	sends  []sentRevision
	before func(ctx context.Context, n int) error
	after  func(ctx context.Context, n int) error
}

// Stream reads a stream's info through the handle, counting each read.
func (h *revisionsHandle) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	h.mu.Lock()
	h.reads++
	h.mu.Unlock()
	return h.JetStream.Stream(ctx, name)
}

func (h *revisionsHandle) PublishMsg(ctx context.Context, msg *natsgo.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	h.mu.Lock()
	h.n++
	n, before, after := h.n, h.before, h.after
	h.mu.Unlock()
	if before != nil {
		if err := before(ctx, n); err != nil {
			return nil, err
		}
	}
	h.mu.Lock()
	sent := len(h.sends)
	h.sends = append(h.sends, sentRevision{subject: msg.Subject, data: bytes.Clone(msg.Data)})
	h.mu.Unlock()
	ack, err := h.JetStream.PublishMsg(ctx, msg, opts...)
	h.mu.Lock()
	h.sends[sent].id = msg.Header.Get(jetstream.MsgIDHeader)
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if after != nil {
		if err := after(ctx, n); err != nil {
			return nil, err
		}
	}
	return ack, nil
}

func (h *revisionsHandle) set(before, after func(ctx context.Context, n int) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.before, h.after = before, after
}

func (h *revisionsHandle) published() []sentRevision {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]sentRevision(nil), h.sends...)
}

func (h *revisionsHandle) attempts() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func (h *revisionsHandle) streamReads() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads
}

// holdPublishes holds each publish of h until the func it answers is called, reporting each held one
// on entered; a publish whose context ends first is answered its context's error.
func (h *revisionsHandle) holdPublishes(entered chan<- int) func() {
	release := make(chan struct{})
	h.set(func(ctx context.Context, n int) error {
		entered <- n
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, nil)
	var once sync.Once
	return func() { once.Do(func() { close(release) }) }
}

// headWrites keeps every write of the evidence bucket's head keys a core subscription sees: its key
// and value.
type headWrites struct {
	mu     sync.Mutex
	writes []*natsgo.Msg
}

func watchHeadWrites(t *testing.T, conn *natsgo.Conn) *headWrites {
	t.Helper()
	w := &headWrites{}
	sub, err := conn.Subscribe("$KV."+cievidence.EvidenceBucketName+".head.>", func(msg *natsgo.Msg) {
		w.mu.Lock()
		w.writes = append(w.writes, msg)
		w.mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *headWrites) all() []*natsgo.Msg {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]*natsgo.Msg(nil), w.writes...)
}

// ledgered is each write w keeps of a source series or a sending state (parseHeadKey), each of which
// carries a ledger (ledgerOf): every write but a series' written key, which carries none.
func (w *headWrites) ledgered() []*natsgo.Msg {
	return slices.DeleteFunc(w.all(), func(msg *natsgo.Msg) bool {
		_, _, _, ok := parseHeadKey(strings.TrimPrefix(msg.Subject, "$KV."+cievidence.EvidenceBucketName+"."))
		return !ok
	})
}

// ledgerOf is the ledger a head write carries: a source series' newest, the one in its record or the
// one in the sending state it carries, whichever names the later transition, each decompressed
// (inflateSource), and a sending state's in its JSON.
func ledgerOf(t *testing.T, msg *natsgo.Msg) headLedger {
	t.Helper()
	type ledgered struct {
		Ledger headLedger `json:"ledger"`
	}
	data := msg.Data
	var sending []byte
	if _, source, _, ok := parseHeadKey(strings.TrimPrefix(msg.Subject, "$KV."+cievidence.EvidenceBucketName+".")); ok && source {
		record, sent, _, err := inflateSource(data)
		if err != nil {
			t.Fatalf("decompress the write of %s: %v", msg.Subject, err)
		}
		data, sending = record, sent
	}
	var value ledgered
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode the write of %s: %v", msg.Subject, err)
	}
	if sending != nil {
		var sent ledgered
		if err := json.Unmarshal(sending, &sent); err != nil {
			t.Fatalf("decode the sending state the write of %s carries: %v", msg.Subject, err)
		}
		if sent.Ledger.Transition > value.Ledger.Transition {
			return sent.Ledger
		}
	}
	return value.Ledger
}

// assertNoHeadOwesAThird fails for any write whose ledger says its head owes more than two revisions.
// It first waits until the watch holds each head key's current entry in evidence: that entry
// committed after every earlier write of its key, and the watch receives a key's writes in that
// order, so the watch then holds every committed head write.
func assertNoHeadOwesAThird(t *testing.T, evidence jetstream.KeyValue, writes *headWrites) {
	t.Helper()
	ctx := testwait.Context(t)
	lister, err := evidence.ListKeysFiltered(ctx, "head.>")
	if err != nil {
		t.Fatalf("list the evidence bucket's head keys: %v", err)
	}
	var current []jetstream.KeyValueEntry
	for key := range lister.Keys() {
		entry, err := evidence.Get(ctx, key)
		if err != nil {
			t.Fatalf("read the head key %s: %v", key, err)
		}
		current = append(current, entry)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("list the evidence bucket's head keys: %v", err)
	}
	testwait.Until(t, "the watch to hold each head key's current entry", func() ([]string, bool) {
		seen := writes.all()
		var missing []string
		for _, entry := range current {
			subject := "$KV." + cievidence.EvidenceBucketName + "." + entry.Key()
			if !slices.ContainsFunc(seen, func(msg *natsgo.Msg) bool { return msg.Subject == subject && bytes.Equal(msg.Data, entry.Value()) }) {
				missing = append(missing, entry.Key())
			}
		}
		return missing, len(missing) == 0
	})
	for _, msg := range writes.ledgered() {
		if ledger := ledgerOf(t, msg); len(ledger.Owed) > 2 {
			t.Fatalf("the write of %s (%s) says its head owes %d revisions: %+v", msg.Subject, ledger.Delta.Kind, len(ledger.Owed), ledger.Owed)
		}
	}
}

// The state machine of one revision (Lists named before code, "State tables"), on a real NATS server:
// its states none, owed as the current revision, owed as kept text, sent, marked, expired and
// refused, and the events of the revisions part and of t-join's (the setting off, the setting on, a
// send started and failed, a join, a restart from on to off with two owed). Each row the store's own
// transitions show runs here; each row a revision loop shows is the named test that runs it. The
// expiry rows run on a lifetime of seconds, each stored time being the server's: the source's expiry
// receipt at its deadline, the expired state, which sends nothing and which a sweep again leaves as
// it is, a write the leader stamps after the deadline it continues, and the backstop's removal after
// the receipt with the series made again.
func TestTheRevisionStateTable(t *testing.T) {
	head := evidenceHead(capturedEvidenceRun(t))
	t.Run("none/a_change", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		snap := r.snapshot(t, head)
		owed := snap.owed()
		if len(owed) != 1 || owed[0].kept || owed[0].LowestSeq != snap.source.Seq || owed[0].Seq != snap.source.Seq ||
			snap.source.Ledger.Changes != 1 || snap.source.Ledger.Delta.Kind != transitionChange || snap.source.Ledger.Transition != 1 {
			t.Fatalf("a first change owes %+v with ledger %+v, want its own revision, counted once", owed, snap.source.Ledger)
		}
	})
	t.Run("owed/a_join", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		first := r.snapshot(t, head).source.Seq
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		snap := r.snapshot(t, head)
		if owed := snap.owed(); len(owed) != 1 || owed[0].LowestSeq != first || owed[0].Seq != snap.source.Seq || snap.source.Ledger.Joined != 1 || snap.source.Ledger.Changes != 2 {
			t.Fatalf("a change before the head's first send owes %+v with ledger %+v, want it joined to the first's revision", owed, snap.source.Ledger)
		}
	})
	t.Run("owed/a_send", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		state := r.recordSetting(t, true)
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		rev, ok, err := r.store.startSend(t.Context(), head)
		if err != nil || !ok {
			t.Fatalf("start the send: %v %v", ok, err)
		}
		snap := r.snapshot(t, head)
		if sending := snap.sending(); sending == nil || *sending != rev.owedRange || snap.sent.Activated != state.Epoch || !snap.activated() ||
			snap.sent.Ledger.Delta.Kind != transitionSend || snap.sent.Ledger.Epoch != state.Epoch || snap.sent.Ledger.Setting != settingOn || snap.sent.Ledger.Mode != modeSending {
			t.Fatalf("the started send in epoch %d with the setting on left %+v, want the head activated in it", state.Epoch, snap.sent)
		}
		text, err := snap.text(rev.owedRevision)
		if err != nil || !bytes.Equal(text, rev.text) {
			t.Fatalf("the started send's text is not the revision's: %v", err)
		}
	})
	t.Run("sent/acknowledged_is_marked", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		observeEvidence(t, r.store, capturedRunAt(t, "completed"))
		rev, _, err := r.store.startSend(t.Context(), head)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := r.store.ackSend(t.Context(), head, rev, true, false); err != nil {
				t.Fatal(err)
			}
		}
		snap := r.snapshot(t, head)
		if len(snap.owed()) != 0 || snap.sending() != nil || snap.acked() != rev.Seq || snap.sent.Ledger.Published.Settled != 1 || len(snap.sent.Ledger.Owed) != 0 {
			t.Fatalf("an acknowledgement marked twice left %+v, want it marked and counted once", snap.sent)
		}
	})
	t.Run("owed/a_send_started_and_failed", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		rev, _, err := r.store.startSend(t.Context(), head)
		if err != nil {
			t.Fatal(err)
		}
		failures, err := r.store.failSend(t.Context(), head, rev, failFullStream)
		if err != nil || failures != 1 {
			t.Fatalf("record the failure: %d %v", failures, err)
		}
		again, _, err := r.store.startSend(t.Context(), head)
		if err != nil || again.owedRange != rev.owedRange || !bytes.Equal(again.text, rev.text) {
			t.Fatalf("the send again took %+v (%v), want the failed revision's sequence and text", again.owedRange, err)
		}
		snap := r.snapshot(t, head)
		if len(snap.owed()) != 1 || snap.sent.Failure != failFullStream || snap.sent.Ledger.Failed.FullStream != 1 {
			t.Fatalf("the failed send left %+v, want its revision owed and its failure counted", snap.sent)
		}
	})
	t.Run("owed/a_change_after_its_first_send_keeps_its_text", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		rev, _, err := r.store.startSend(t.Context(), head)
		if err != nil {
			t.Fatal(err)
		}
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		snap := r.snapshot(t, head)
		owed := snap.owed()
		if len(owed) != 2 || !owed[0].kept || owed[0].owedRange != rev.owedRange || !bytes.Equal(snap.source.Kept.Text, rev.text) ||
			owed[1].LowestSeq != snap.source.Seq || snap.source.Ledger.Joined != 0 {
			t.Fatalf("a change after the first send owes %+v, want the frozen revision kept with its text and a revision of its own", owed)
		}
	})
	t.Run("owed/the_setting_on", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		off := r.recordSetting(t, false)
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		if snap := r.snapshot(t, head); snap.source.Ledger.Setting != settingOff || snap.source.Ledger.Epoch != off.Epoch || snap.source.Ledger.Mode != modeJoining {
			t.Fatalf("a change while the setting is off stamped %+v, want off in epoch %d, joining", snap.source.Ledger, off.Epoch)
		}
		// A send while the setting is off activates nothing.
		rev, _, err := r.store.startSend(t.Context(), head)
		if err != nil {
			t.Fatal(err)
		}
		if snap := r.snapshot(t, head); snap.sent.Activated != 0 || snap.activated() {
			t.Fatalf("a send while the setting is off activated the head: %+v", snap.sent)
		}
		if _, err := r.store.ackSend(t.Context(), head, rev, false, false); err != nil {
			t.Fatal(err)
		}
		on := r.recordSetting(t, true)
		if on.Epoch <= off.Epoch || !on.EligibleFrom.IsZero() {
			t.Fatalf("turning the setting on left the publishing state %+v, want an epoch above %d and no eligibility boundary", on, off.Epoch)
		}
		if again := r.recordSetting(t, true); again.Setting != on.Setting || again.Epoch != on.Epoch || !again.EligibleFrom.IsZero() {
			t.Fatalf("a start with the setting unchanged moved the publishing state from %+v to %+v", on, again)
		}
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		if snap := r.snapshot(t, head); snap.activated() || snap.source.Ledger.Epoch != on.Epoch || snap.source.Ledger.Setting != settingOn {
			t.Fatalf("the head is activated before its own first send in epoch %d: %+v", on.Epoch, snap.sent)
		}
		if _, _, err := r.store.startSend(t.Context(), head); err != nil {
			t.Fatal(err)
		}
		if snap := r.snapshot(t, head); !snap.activated() || snap.sent.Activated != on.Epoch {
			t.Fatalf("the head's first send in epoch %d left %+v, want it activated in that epoch", on.Epoch, snap.sent)
		}
		if kept := r.recordSetting(t, false); kept.Epoch != on.Epoch || r.snapshot(t, head).activated() {
			t.Fatalf("turning the setting off moved the epoch to %d from %d or left the head activated", kept.Epoch, on.Epoch)
		}
	})
	t.Run("owed/the_sources_expiry_receipt", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.living(2 * time.Second)
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		before := r.awaitPast(t, r.store, head)
		if outcome, err := r.store.expireHead(t.Context(), head); err != nil || outcome != expiryWritten {
			t.Fatalf("the sweep of the due series answered %v, %v; want its receipt written", outcome, err)
		}
		snap := r.snapshot(t, head)
		receipt := snap.receipt
		if receipt == nil || receipt.Series != before.source.Series || receipt.Count != 1 || len(receipt.Revisions) != 1 ||
			receipt.Revisions[0] != (owedRange{before.source.Seq, before.source.Seq}) || receipt.Seq != before.source.Seq || receipt.Excluded != nil ||
			!receipt.LastChange.Equal(before.sourceTime) || !receipt.ExpiredAt.Equal(before.due) || !before.due.Equal(before.sourceTime.Add(2*time.Second)) {
			t.Fatalf("the receipt is %+v, want the series %s's one owed revision %d, last changed %s and expired at %s", receipt, before.source.Series,
				before.source.Seq, before.sourceTime, before.due)
		}
		if l := receipt.Ledger; l.Expired != 1 || l.Changes != 1 || l.Delta.Kind != transitionExpire || l.Predecessor != before.ledger().Transition ||
			l.Transition != before.ledger().Transition+1 || len(l.Owed) != 0 || len(snap.owed()) != 0 {
			t.Fatalf("the receipt's ledger is %+v, want the expiry counted once, after the series' last transition", l)
		}
		_, frame := r.storedSource(t, head)
		record, err := inflateValue(frame.record)
		if err != nil || len(frame.kept)+len(frame.sending)+len(frame.sent) != 0 || strings.Contains(string(record), `"record"`) {
			t.Fatalf("the stored receipt holds evidence or a revision's text (%v): %s", err, record)
		}
	})
	t.Run("expired/nothing_is_sent_and_a_sweep_again_changes_nothing", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.living(2 * time.Second)
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		r.awaitPast(t, r.store, head)
		// The send itself finds the series due and expires it first.
		if rev, ok, err := r.store.startSend(t.Context(), head); err != nil || ok {
			t.Fatalf("a send of the expired series took %+v (%t, %v), want nothing to send", rev.owedRange, ok, err)
		}
		expired := r.snapshot(t, head)
		if expired.receipt == nil || expired.receipt.Count != 1 {
			t.Fatalf("the send left %+v, want the series' receipt written first", expired.receipt)
		}
		if outcome, err := r.store.expireHead(t.Context(), head); err != nil || outcome != expiryNone {
			t.Fatalf("a sweep again answered %v, %v; want nothing written", outcome, err)
		}
		if again := r.snapshot(t, head); again.frontier != expired.frontier {
			t.Fatalf("a sweep again wrote the head: frontier %d, was %d", again.frontier, expired.frontier)
		}
	})
	t.Run("owed/a_write_the_leader_stamps_after_the_deadline_it_continues", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.living(2 * time.Second)
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		old := r.awaitPast(t, r.store, head)
		// A writer whose clock reads two seconds behind checks the deadline before its write and
		// passes; the leader stores the write after the deadline it continues.
		observeEvidence(t, r.skewed(t, -2*time.Second), capturedRunAt(t, "in_progress"))
		receipt := r.receiptOf(t, head, old.source.Series)
		if receipt.Excluded == nil || receipt.Excluded.Predecessor != old.ledger().Transition || receipt.Count != 1 || receipt.Ledger.Changes != 1 ||
			receipt.Ledger.Expired != 1 || receipt.Revisions[0] != (owedRange{old.source.Seq, old.source.Seq}) {
			t.Fatalf("the receipt is %+v, want the post-deadline write left out and the series' one revision expired", receipt)
		}
		snap := r.snapshot(t, head)
		if snap.source.Series == old.source.Series || snap.source.Ledger.After != old.source.Series || snap.source.Ledger.Changes != 1 ||
			snap.source.Seq <= receipt.Excluded.Seq || len(snap.source.Record.CheckRuns) != 1 || snap.source.Record.CheckRuns[0].Status != cievidence.RunInProgress {
			t.Fatalf("the late input made %+v, want the first change of the next series, carrying it alone", snap.source.Ledger)
		}
		if line := r.logs.Lines("ci evidence write landed after its deadline"); !strings.Contains(line, old.source.Series) {
			t.Fatalf("no line logs the write that landed after its deadline:\n%s", r.logs.String())
		}
	})
	t.Run("expired/the_backstops_removal_after_the_receipt_and_the_series_made_again", func(t *testing.T) {
		bucket := evidenceBucketConfig()
		bucket.TTL = 3 * time.Second
		r := newRevisionRig(t, bucket)
		r.living(time.Second)
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		old := r.awaitPast(t, r.store, head)
		if outcome, err := r.store.expireHead(t.Context(), head); err != nil || outcome != expiryWritten {
			t.Fatalf("the sweep answered %v, %v", outcome, err)
		}
		receipt := r.receiptOf(t, head, old.source.Series)
		r.awaitSnapshot(t, head, "the bucket's MaxAge to remove the receipt", func(snap headSnapshot) bool { return snap.frontier == 0 })
		observeEvidence(t, r.store, capturedRunAt(t, "queued"))
		snap := r.snapshot(t, head)
		if snap.receipt != nil || snap.source.Series == old.source.Series || snap.source.Ledger.After != "" || snap.source.Ledger.Changes != 1 ||
			snap.source.Seq <= receipt.Seq || len(snap.owed()) != 1 {
			t.Fatalf("the series made again after the backstop is %+v at %d, want a new series of one change above %d, following no receipt", snap.source.Ledger, snap.source.Seq, receipt.Seq)
		}
	})
	t.Run("owed/the_setting_off", TestTheSettingOffJoinsEachHeadsChangesIntoOneOwedRevision)
	t.Run("owed/a_join_after_a_send_started_and_failed", TestTheChangesAfterAFailedSendJoinOneRevisionAndAreCounted)
	t.Run("owed_two/a_restart_from_on_to_off", TestTurningTheSettingOffKeepsTheRevisionsAHeadOwes)
	t.Run("owed_two/a_third_change_with_no_slot", TestTwoSlotsBackpressureAThirdHealthyRecordCommit)
	t.Run("owed/a_change_of_an_activated_head", TestNoChangeJoinsAnotherWhileTheStreamTakesEachRevision)
	t.Run("sent/a_lost_acknowledgement_and_a_crash_between_send_and_mark", TestASendAgainKeepsTheSequenceAndTextOfItsFirstSend)
	t.Run("owed/no_stream_a_full_stream_a_timeout", TestAFailedRevisionStaysOwedUntilTheStreamTakesIt)
	t.Run("refused/a_record_over_the_bound", TestARevisionOverTheBoundIsRefusedWithItsReason)
	t.Run("owed/a_restart", TestARestartBeforeASettlementFindsItsOwedRevision)
	t.Run("owed/a_cache_eviction", TestAnEvictionBeforeItsTimerFindsItsOwedRevision)
}

// Each change of a head's record after the head's first frozen send publishes one revision on the
// head's subject: queued, in progress and completed, each with the next sequence, carrying the whole
// record, and none other. The revisions Dispatch's durable takes are the fixture Dispatch's copy reads
// (revisionFixture), which -update-revisions rewrites: the store stamps on a fake that stands, so
// each sequence and each revision's text is the same on every run.
func TestEachChangeOfARecordPublishesOneRevision(t *testing.T) {
	fake := standingFake()
	r := newRevisionRig(t, evidenceBucketConfig(), WithClock(stampsOn(t, fake)))
	r.makeStream(t, nil)
	durable := r.durable(t)
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	head := evidenceHead(capturedEvidenceRun(t))
	var received []receivedRevision
	for _, status := range []string{"queued", "in_progress", "completed"} {
		observeEvidence(t, r.store, capturedRunAt(t, status))
		seq := r.snapshot(t, head).source.Seq
		got := r.receive(t, durable, 1)[0]
		run := got.revision.Record.CheckRuns
		if got.revision.Seq != seq || got.revision.LowestSeq != seq || len(run) != 1 || string(run[0].Status) != status ||
			got.Subject != cievidence.HeadSubject(head) || got.MsgID != revisionMsgID(head, seq) {
			t.Fatalf("the %s change's revision is %+v on %s (%s), want its own revision %d carrying the run %s", status, got.revision, got.Subject, got.MsgID, seq, status)
		}
		received = append(received, got)
	}
	for i := 1; i < len(received); i++ {
		if received[i].revision.Seq != received[i-1].revision.Seq+1 || !cievidence.RevisionNewer(received[i-1].revision, received[i].revision) {
			t.Fatalf("revision %d's sequence %d does not follow %d", i, received[i].revision.Seq, received[i-1].revision.Seq)
		}
	}
	r.awaitSnapshot(t, head, "the last revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
	if last := r.streamLastSeq(t); last != 3 {
		t.Fatalf("the stream stored %d revisions, want one for each of the three changes", last)
	}
	// The acknowledgement commits before sendNext logs it.
	lines := testwait.Until(t, "all acknowledged revisions to be logged", func() ([]map[string]any, bool) {
		lines := loggedLines(r.logs, "ci revision acknowledged")
		return lines, len(lines) >= len(received)
	})
	if len(lines) != 3 {
		t.Fatalf("%d acknowledged-revision lines, want three:\n%s", len(lines), r.logs.String())
	}
	for i, line := range lines {
		rev := received[i].revision
		want := map[string]any{"repo": head.Owner + "/" + head.Repo, "sha": head.SHA, "seq": float64(rev.Seq), "lowest_seq": float64(rev.LowestSeq),
			"stream_seq": float64(received[i].Stream), "settled": rev.Settled, "complete": rev.Complete, "checks": float64(len(rev.Record.CheckRuns)), "answers_read": rev.AnswersRead}
		for field, value := range want {
			if line[field] != value {
				t.Errorf("the acknowledged-revision line %d has %s = %v, want %v: %v", i, field, line[field], value, line)
			}
		}
		if at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["at"])); err != nil || at.IsZero() {
			t.Errorf("the acknowledged-revision line %d has no time: %v", i, line["at"])
		}
	}

	recorded, err := json.MarshalIndent(received, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	recorded = append(recorded, '\n')
	if *updateRevisionFixture {
		if err := os.MkdirAll(filepath.Dir(revisionFixture), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(revisionFixture, recorded, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(revisionFixture)
	if err != nil {
		t.Fatalf("read the recorded revisions (go test -run %s -update-revisions writes them): %v", t.Name(), err)
	}
	var wantRevisions []receivedRevision
	if err := json.Unmarshal(want, &wantRevisions); err != nil {
		t.Fatalf("decode %s: %v", revisionFixture, err)
	}
	// Each recorded text is a revision of its subject and decompresses to the JSON beside it, as a
	// reader of the file takes it.
	for i, rev := range wantRevisions {
		decoded, err := inflateValue(rev.Data)
		if _, decodeErr := cievidence.DecodeRevision(rev.Subject, rev.Data); decodeErr != nil || err != nil || string(decoded) != rev.Decoded {
			t.Fatalf("%s's revision %d is no revision of %s whose text decompresses to its decoded JSON: %v, %v", revisionFixture, i, rev.Subject, decodeErr, err)
		}
	}
	// The published texts are held to the recording by everything but their compressed bytes:
	// compress/flate promises no byte-stable output across Go releases for the same JSON, so a text
	// is the same revision when its subject, message id, stream sequence and decompressed JSON are.
	project := func(revisions []receivedRevision) []receivedRevision {
		out := make([]receivedRevision, len(revisions))
		for i, rev := range revisions {
			out[i] = receivedRevision{Subject: rev.Subject, MsgID: rev.MsgID, Stream: rev.Stream, Decoded: rev.Decoded}
		}
		return out
	}
	if got, wantProjected := project(received), project(wantRevisions); !reflect.DeepEqual(got, wantProjected) {
		t.Fatalf("the revisions the loop published are not %s:\n%s\nwant:\n%s", revisionFixture, recorded, want)
	}
}

// A queued check publishes a revision: a record that has not settled is owed and sent all the same.
func TestAQueuedCheckPublishesARevision(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	o := capturedRunAt(t, "queued")
	observeEvidence(t, r.store, o)
	seq := r.snapshot(t, evidenceHead(o)).source.Seq
	got := r.receive(t, durable, 1)[0].revision
	if got.Seq != seq || got.Settled || len(got.Record.CheckRuns) != 1 || got.Record.CheckRuns[0].Status != cievidence.RunQueued {
		t.Fatalf("the queued check's revision is %+v, want sequence %d, not settled, carrying the queued run", got, seq)
	}
}

// A record that expires and is made again goes on with sequences above every one it had: the bucket's
// age removes the head's state, and the new series' first revision is newer than the old series' last
// by the package's revision order.
func TestARecreatedRecordsRevisionsKeepRising(t *testing.T) {
	bucket := evidenceBucketConfig()
	bucket.TTL = 2 * time.Second
	r := newRevisionRig(t, bucket)
	r.makeStream(t, nil)
	durable := r.durable(t)
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	first := r.receive(t, durable, 1)[0].revision
	observeEvidence(t, r.store, capturedRunAt(t, "completed"))
	last := r.receive(t, durable, 1)[0].revision
	old := r.snapshot(t, head).source.Series
	r.awaitSnapshot(t, head, "the head's state to expire", func(snap headSnapshot) bool { return snap.frontier == 0 })
	observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
	again := r.receive(t, durable, 1)[0].revision
	snap := r.snapshot(t, head)
	if snap.source.Series == old || again.Seq <= last.Seq || last.Seq <= first.Seq || !cievidence.RevisionNewer(last, again) {
		t.Fatalf("the record made again (series %s after %s) published %d after %d and %d, want a sequence above every earlier one", snap.source.Series, old, again.Seq, first.Seq, last.Seq)
	}
}

// A send again keeps the sequence, text and message id of the revision's first send, after a lost
// acknowledgement inside the stream's duplicate window and after a crash between a publish and its
// mark past it, with a later change of the head made before the send again: the stream keeps one copy
// inside the window, and past it the consumer drops the second copy by the package's revision order.
// The later change takes the next sequence, in a revision of its own. The text is the compressed
// bytes the first send stored, never encoded again: with the store's encoder changed after the first
// send to one that writes other bytes for the same JSON (plantEncoder), the send again still carries
// the first send's bytes, and so does the kept slot a later change fills, and each send of it.
func TestASendAgainKeepsTheSequenceAndTextOfItsFirstSend(t *testing.T) {
	t.Run("a lost acknowledgement inside the duplicate window", func(t *testing.T) {
		fake := standingFake()
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		handle := &revisionsHandle{JetStream: r.js}
		handle.set(nil, func(_ context.Context, n int) error {
			if n == 1 {
				return context.DeadlineExceeded
			}
			return nil
		})
		r.startLoop(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true, Clock: fake})
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		observeEvidence(t, r.store, o)
		failed := r.awaitSnapshot(t, head, "the send whose acknowledgement was lost", func(snap headSnapshot) bool { return snap.sent.Failures == 1 })
		if failed.sent.Failure != failTimeout {
			t.Fatalf("a lost acknowledgement was recorded as %q, want %q", failed.sent.Failure, failTimeout)
		}
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		later := r.snapshot(t, head)
		first := handle.published()[0]
		if later.source.Kept == nil || !bytes.Equal(later.source.Kept.Text, first.data) || later.source.Seq == failed.source.Seq {
			t.Fatalf("the later change did not keep the first send's text: %+v", later.source.Kept)
		}
		if _, frame := r.storedSource(t, head); !bytes.Equal(frame.kept, first.data) {
			t.Fatalf("the stored value keeps %d bytes of kept text, want the first send's %d bytes as sent", len(frame.kept), len(first.data))
		}
		fake.AwaitArmedAt(t, "the wait after the lost acknowledgement", fake.Now().Add(revisionRetry.Wait(0)))
		fake.Advance(revisionRetry.Wait(0))
		got := r.receive(t, durable, 2)
		sends := handle.published()
		if len(sends) != 3 || !bytes.Equal(sends[1].data, first.data) || sends[1].id != first.id || first.id != got[0].MsgID || sends[1].subject != first.subject {
			t.Fatalf("the send again carried another text or id: %d sends, the first under the id %q, the stream's copy under %q", len(sends), first.id, got[0].MsgID)
		}
		if got[0].revision.Seq != failed.source.Seq || !bytes.Equal(got[0].Data, first.data) || got[1].revision.Seq != later.source.Seq || got[1].revision.LowestSeq != later.source.Seq {
			t.Fatalf("the durable took %d then %d, want the first send's revision %d once, then the later change's %d", got[0].revision.Seq, got[1].revision.Seq, failed.source.Seq, later.source.Seq)
		}
		if last := r.streamLastSeq(t); last != 2 {
			t.Fatalf("the stream stored %d messages, want the send again inside the window kept once", last)
		}
	})
	t.Run("a send again after the store's encoder changed carries its first send's bytes", func(t *testing.T) {
		fake := standingFake()
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		plant := plantEncoder(r.store)
		handle := &revisionsHandle{JetStream: r.js}
		handle.set(nil, func(_ context.Context, n int) error {
			if n == 1 {
				return context.DeadlineExceeded
			}
			return nil
		})
		r.startLoop(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true, Clock: fake})
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		observeEvidence(t, r.store, o)
		failed := r.awaitSnapshot(t, head, "the send whose acknowledgement was lost", func(snap headSnapshot) bool { return snap.sent.Failures == 1 })
		first := handle.published()[0]
		plant(t, failed.source.revision(), first.data)
		if _, frame := r.storedSource(t, head); !bytes.Equal(frame.sent, first.data) {
			t.Fatalf("the stored value keeps %d bytes of first-send text, want the first send's %d bytes as sent", len(frame.sent), len(first.data))
		}
		fake.AwaitArmedAt(t, "the wait after the lost acknowledgement", fake.Now().Add(revisionRetry.Wait(0)))
		fake.Advance(revisionRetry.Wait(0))
		r.awaitSnapshot(t, head, "the send again marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		sends := handle.published()
		if len(sends) != 2 || !bytes.Equal(sends[1].data, first.data) || sends[1].id != first.id {
			t.Fatalf("the send again after the encoder changed carried %d bytes (%d sends), want the first send's %d bytes under its id %s", len(sends[len(sends)-1].data), len(sends), len(first.data), first.id)
		}
		if got := r.receive(t, durable, 1)[0]; got.revision.Seq != failed.source.Seq || !bytes.Equal(got.Data, first.data) {
			t.Fatalf("the durable took the revision %d of %d bytes, want the first send's %d of %d bytes", got.revision.Seq, len(got.Data), failed.source.Seq, len(first.data))
		}
		if last := r.streamLastSeq(t); last != 1 {
			t.Fatalf("the stream stored %d messages, want the send again inside the window kept once", last)
		}
	})
	t.Run("a kept slot filled after the store's encoder changed holds its first send's bytes", func(t *testing.T) {
		fake := standingFake()
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		plant := plantEncoder(r.store)
		handle := &revisionsHandle{JetStream: r.js}
		handle.set(nil, func(_ context.Context, n int) error {
			if n == 1 {
				return context.DeadlineExceeded
			}
			return nil
		})
		r.startLoop(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true, Clock: fake})
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		observeEvidence(t, r.store, o)
		failed := r.awaitSnapshot(t, head, "the send whose acknowledgement was lost", func(snap headSnapshot) bool { return snap.sent.Failures == 1 })
		first := handle.published()[0]
		plant(t, failed.source.revision(), first.data)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		later := r.snapshot(t, head)
		if kept := later.source.Kept; kept == nil || kept.Seq != failed.source.Seq || !bytes.Equal(kept.Text, first.data) {
			t.Fatalf("the kept slot filled after the encoder changed holds %s, want the revision %d with the first send's %d bytes as sent", keptOf(kept), failed.source.Seq, len(first.data))
		}
		if _, frame := r.storedSource(t, head); !bytes.Equal(frame.kept, first.data) || len(frame.sent) != 0 {
			t.Fatalf("the stored value keeps %d bytes of kept text and %d of first-send text, want the first send's %d bytes kept and none sent", len(frame.kept), len(frame.sent), len(first.data))
		}
		fake.AwaitArmedAt(t, "the wait after the lost acknowledgement", fake.Now().Add(revisionRetry.Wait(0)))
		fake.Advance(revisionRetry.Wait(0))
		got := r.receive(t, durable, 2)
		sends := handle.published()
		if len(sends) != 3 || !bytes.Equal(sends[1].data, first.data) || sends[1].id != first.id {
			t.Fatalf("the kept revision's send again carried %d bytes (%d sends), want the first send's %d bytes under its id %s", len(sends[min(1, len(sends)-1)].data), len(sends), len(first.data), first.id)
		}
		if got[0].revision.Seq != failed.source.Seq || !bytes.Equal(got[0].Data, first.data) || got[1].revision.Seq != later.source.Seq {
			t.Fatalf("the durable took %d then %d, want the first send's revision %d with its bytes, then the later change's %d", got[0].revision.Seq, got[1].revision.Seq, failed.source.Seq, later.source.Seq)
		}
	})
	t.Run("a crash between a publish and its mark past the duplicate window", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		const window = 100 * time.Millisecond
		r.makeStream(t, func(c *jetstream.StreamConfig) { c.Duplicates = window })
		durable := r.durable(t)
		crashing := &revisionsHandle{JetStream: r.js}
		crashed := make(chan struct{}, 1)
		crashing.set(nil, func(ctx context.Context, _ int) error {
			crashed <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		})
		_, stop := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: crashing, Send: true})
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		observeEvidence(t, r.store, o)
		testwait.Receive(t, "the publish before the crash", crashed)
		sent := r.snapshot(t, head)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		stop()
		later := r.snapshot(t, head)
		if sending := later.sending(); sending == nil || sending.Seq != sent.source.Seq || later.acked() != 0 {
			t.Fatalf("the crashed process marked its send: %+v", later.sent)
		}
		testwait.Pause(3 * window)
		resending := &revisionsHandle{JetStream: r.js}
		r.startLoop(t, r.reopen(t), RevisionLoopConfig{Revisions: resending, Send: true})
		got := r.receive(t, durable, 3)
		first := crashing.published()[0]
		again := resending.published()[0]
		if !bytes.Equal(again.data, first.data) || again.id != first.id || !bytes.Equal(got[0].Data, got[1].Data) || got[0].Stream == got[1].Stream {
			t.Fatalf("past the window the send again carried another text or id, or the stream kept one copy: %+v", got)
		}
		var held cievidence.Revision
		var taken []uint64
		for _, rev := range got {
			if held.Seq == 0 || cievidence.RevisionNewer(held, rev.revision) {
				held = rev.revision
				taken = append(taken, rev.revision.Seq)
			}
		}
		if len(taken) != 2 || taken[0] != sent.source.Seq || taken[1] != later.source.Seq {
			t.Fatalf("the consumer took %v, want the crashed send's revision once and the later change's after it", taken)
		}
	})
}

// keptOf names kept for a failure: its range and the length of its text, or none.
func keptOf(kept *keptRevision) string {
	if kept == nil {
		return "no revision"
	}
	return fmt.Sprintf("the revision %d to %d with %d bytes of text", kept.LowestSeq, kept.Seq, len(kept.Text))
}

// otherBytes is a revision's text in other compressed bytes than cievidence.EncodeRevision writes
// for the same JSON: the JSON EncodeRevision compresses, compressed by compress/flate with Huffman
// coding alone, a stream cievidence.DecodeRevision reads as it reads any other deflate stream.
func otherBytes(rev cievidence.Revision) ([]byte, error) {
	text, err := cievidence.EncodeRevision(rev)
	if err != nil {
		return nil, err
	}
	plain, err := inflateValue(text)
	if err != nil {
		return nil, err
	}
	var compressed bytes.Buffer
	writer, err := flate.NewWriter(&compressed, flate.HuffmanOnly)
	if err != nil {
		return nil, err
	}
	if _, err := writer.Write(plain); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

// plantEncoder sets store's encoder (Store.encodeRevision) to cievidence.EncodeRevision and answers
// the func that switches it to otherBytes; the switch is atomic, so the store's revision loop may
// encode at any moment. The func fails t unless otherBytes writes other bytes than sent, the first
// send's text of rev, for the same revision a reader takes: a row that plants it proves nothing
// otherwise.
func plantEncoder(store *Store) func(t *testing.T, rev cievidence.Revision, sent []byte) {
	var planted atomic.Bool
	store.encodeRevision = func(rev cievidence.Revision) ([]byte, error) {
		if planted.Load() {
			return otherBytes(rev)
		}
		return cievidence.EncodeRevision(rev)
	}
	return func(t *testing.T, rev cievidence.Revision, sent []byte) {
		t.Helper()
		other, err := otherBytes(rev)
		if err != nil || bytes.Equal(other, sent) {
			t.Fatalf("the planted encoder writes the first send's %d bytes for the revision %d (%v), want other bytes", len(sent), rev.Seq, err)
		}
		got, err := cievidence.DecodeRevision(cievidence.HeadSubject(rev.Head()), other)
		if want, wantErr := cievidence.DecodeRevision(cievidence.HeadSubject(rev.Head()), sent); err != nil || wantErr != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("the planted encoder's text decodes to %+v (%v), want the first send's revision %+v (%v)", got, err, want, wantErr)
		}
		planted.Store(true)
	}
}

// After the head's first frozen send, no healthy change joins another: two changes committed while no
// send runs become two revisions, each covering its own change alone.
func TestNoChangeJoinsAnotherWhileTheStreamTakesEachRevision(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	_, stop := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	r.receive(t, durable, 1)
	r.awaitSnapshot(t, head, "the first revision marked", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })
	stop()
	observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
	second := r.snapshot(t, head).source.Seq
	observeEvidence(t, r.store, capturedRunAt(t, "completed"))
	snap := r.snapshot(t, head)
	if snap.source.Ledger.Joined != 0 {
		t.Fatalf("an activated head counted %d joined changes", snap.source.Ledger.Joined)
	}
	r.startLoop(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: true})
	got := r.receive(t, durable, 2)
	for i, want := range []uint64{second, snap.source.Seq} {
		if got[i].revision.Seq != want || got[i].revision.LowestSeq != want {
			t.Fatalf("revision %d covers %d to %d, want the change %d alone", i, got[i].revision.LowestSeq, got[i].revision.Seq, want)
		}
	}
}

// A revision's range starts at its first carried change: a revision of three changes that joined
// before the head's first send covers from the first to the third, inclusive, and counts two joined;
// an unjoined revision covers its own change alone.
func TestTheRevisionRangeStartsAtItsFirstCarriedChange(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	head := evidenceHead(capturedEvidenceRun(t))
	var seqs []uint64
	for _, status := range []string{"queued", "in_progress", "completed"} {
		observeEvidence(t, r.store, capturedRunAt(t, status))
		seqs = append(seqs, r.snapshot(t, head).source.Seq)
	}
	snap := r.snapshot(t, head)
	if snap.source.Ledger.Changes != 3 || snap.source.Ledger.Joined != 2 {
		t.Fatalf("three changes of one revision counted %d changes and %d joined, want 3 and 2", snap.source.Ledger.Changes, snap.source.Ledger.Joined)
	}
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	joined := r.receive(t, durable, 1)[0].revision
	if joined.LowestSeq != seqs[0] || joined.Seq != seqs[2] || joined.Record.CheckRuns[0].Status != cievidence.RunCompleted {
		t.Fatalf("the joined revision covers %d to %d, want %d to %d with the completed run", joined.LowestSeq, joined.Seq, seqs[0], seqs[2])
	}
	for _, seq := range seqs {
		if !joined.Covers(head, seq) {
			t.Fatalf("the joined revision does not cover its change %d", seq)
		}
	}
	if joined.Covers(head, seqs[0]-1) || joined.Covers(head, seqs[2]+1) {
		t.Fatal("the joined revision covers a change it does not carry")
	}
	r.awaitSnapshot(t, head, "the joined revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
	other := capturedRunAt(t, "queued")
	other.CheckRunID++
	observeEvidence(t, r.store, other)
	own := r.snapshot(t, head)
	alone := r.receive(t, durable, 1)[0].revision
	if alone.LowestSeq != own.source.Seq || alone.Seq != own.source.Seq || own.source.Ledger.Joined != 2 || own.source.Ledger.Changes != 4 {
		t.Fatalf("the unjoined revision covers %d to %d with ledger %+v, want %d alone", alone.LowestSeq, alone.Seq, own.source.Ledger, own.source.Seq)
	}
}

// Once the stream takes revisions, each head's owed revisions are published in the order of their
// sequence: a head owing two (the kept and the current) publishes the kept one first, and a second
// head's revision goes out too.
func TestOwedRevisionsArePublishedInTheOrderOfTheirSequence(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	_, stop := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	r.receive(t, durable, 1)
	r.awaitSnapshot(t, head, "the first revision marked", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })
	stop()
	observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
	observeEvidence(t, r.store, capturedRunAt(t, "completed"))
	owed := r.snapshot(t, head).owed()
	other := capturedRunAt(t, "queued")
	other.SHA = "0123456789abcdef0123456789abcdef01234567"
	observeEvidence(t, r.store, other)
	if len(owed) != 2 {
		t.Fatalf("the head owes %d revisions, want two", len(owed))
	}
	r.startLoop(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: true})
	var order []uint64
	otherHead := false
	for _, got := range r.receive(t, durable, 3) {
		switch got.revision.Head() {
		case head:
			order = append(order, got.revision.Seq)
		case evidenceHead(other):
			otherHead = true
		}
	}
	if len(order) != 2 || order[0] != owed[0].Seq || order[1] != owed[1].Seq || !otherHead {
		t.Fatalf("the head's revisions went out as %v, want %d then %d, and the other head's too", order, owed[0].Seq, owed[1].Seq)
	}
}

// signGitHub is GitHub's signature of body under secret, its X-Hub-Signature-256.
func signGitHub(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// deliverCheckRun is the listener's webhook answer to a delivery of the captured check run
// (contracts/testdata/ci/check_run-completed.json) as run id, queued, on capturedEvidenceRun's head:
// changed are check_run.id, its status, conclusion and completion, and the repository's owner.
func deliverCheckRun(t *testing.T, handler func(*httptest.ResponseRecorder, []byte, string), id uint64, delivery string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := os.ReadFile("../contracts/testdata/ci/check_run-completed.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	run := body["check_run"].(map[string]any)
	run["id"], run["status"], run["conclusion"], run["completed_at"] = id, "queued", nil, nil
	run["app"].(map[string]any)["slug"] = capturedEvidenceRun(t).AppSlug
	body["action"] = "created"
	body["repository"].(map[string]any)["owner"].(map[string]any)["login"] = capturedEvidenceRun(t).Owner
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	handler(rr, encoded, delivery)
	return rr
}

// Two slots backpressure a third healthy change while the stream takes revisions: with the head's
// kept and current revisions owed, the third change waits before it commits, and commits once the
// stream's acknowledgement of the kept one frees a slot; a third change whose deadline passes first
// commits nothing, its refusal counted and logged and its webhook delivery answered failed, and the
// same delivery again commits and is published in order. No head ever owes a third revision.
func TestTwoSlotsBackpressureAThirdHealthyRecordCommit(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	writes := watchHeadWrites(t, r.conn)
	handle := &revisionsHandle{JetStream: r.js}
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true})
	waiting := make(chan struct{}, 16)
	r.store.slotHook = func(cievidence.Head) {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	const secret = "s"
	gh := webhook.GitHubHandler(secret, "@legion", "", "", nil, r.store, webhook.NewBodyBudget(webhook.DefaultBodyBudget, nil))
	handler := func(rr *httptest.ResponseRecorder, body []byte, delivery string) {
		req := httptest.NewRequest("POST", "/webhook/github", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", "check_run")
		req.Header.Set("X-Hub-Signature-256", signGitHub(secret, body))
		gh.ServeHTTP(rr, req)
	}

	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	r.receive(t, durable, 1)
	r.awaitSnapshot(t, head, "the first revision marked", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })

	// fill holds the next publish and fills both slots: the change in progress, whose send is held,
	// and a second run's change, which keeps it.
	fill := func(changes ...contracts.CIObservation) (func(), []uint64) {
		entered := make(chan int, 4)
		release := handle.holdPublishes(entered)
		var seqs []uint64
		for i, change := range changes {
			observeEvidence(t, r.store, change)
			seqs = append(seqs, r.snapshot(t, head).source.Seq)
			if i == 0 {
				testwait.Receive(t, "the held publish of the first change", entered)
			}
		}
		snap := r.snapshot(t, head)
		if owed := snap.owed(); len(owed) != 2 || owed[0].Seq != seqs[0] || owed[1].Seq != seqs[1] {
			t.Fatalf("the two changes owe %+v, want the held one kept and the second current", owed)
		}
		return release, seqs
	}

	second := capturedRunAt(t, "queued")
	second.CheckRunID += 10
	release, held := fill(capturedRunAt(t, "in_progress"), second)
	frontier := r.snapshot(t, head).frontier
	third := capturedRunAt(t, "queued")
	third.CheckRunID += 20
	done := make(chan error, 1)
	go func() { done <- r.store.Record(context.Background(), third) }()
	testwait.Receive(t, "the third change to wait for a slot", waiting)
	if snap := r.snapshot(t, head); snap.frontier != frontier {
		t.Fatalf("the third change wrote the head (frontier %d, was %d) before a slot freed", snap.frontier, frontier)
	}
	release()
	if err := testwait.Receive(t, "the third change once a slot freed", done); err != nil {
		t.Fatalf("the third change failed once a slot freed: %v", err)
	}
	// The head's ledger numbers its transitions in the order they committed. The watch records each
	// write on its subscription's own goroutine, which Record's return does not wait for, so the
	// order is read once the watch holds both transitions.
	type slotOrder struct{ ackAt, thirdAt uint64 }
	order := testwait.Until(t, "the acknowledgement that freed a slot and the third change among the head's writes", func() (slotOrder, bool) {
		var at slotOrder
		for _, msg := range writes.ledgered() {
			ledger := ledgerOf(t, msg)
			switch {
			case ledger.Delta.Kind == transitionAck && ledger.Delta.Seq == held[0]:
				at.ackAt = ledger.Transition
			case ledger.Delta.Kind == transitionChange && ledger.Delta.Seq > held[1] && at.thirdAt == 0:
				at.thirdAt = ledger.Transition
			}
		}
		return at, at.ackAt != 0 && at.thirdAt != 0
	})
	if order.ackAt == 0 || order.thirdAt <= order.ackAt {
		t.Fatalf("the third change committed at %d, the acknowledgement that freed its slot at %d", order.thirdAt, order.ackAt)
	}
	got := r.receive(t, durable, 3)
	committed := r.snapshot(t, head).source.Seq
	for i, want := range []uint64{held[0], held[1], committed} {
		if got[i].revision.Seq != want || got[i].revision.LowestSeq != want {
			t.Fatalf("revision %d covers %d to %d, want the change %d alone", i, got[i].revision.LowestSeq, got[i].revision.Seq, want)
		}
	}
	r.awaitSnapshot(t, head, "every revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })

	// A third change whose deadline passes before a slot frees commits nothing.
	fourth := capturedRunAt(t, "queued")
	fourth.CheckRunID += 30
	fifth := capturedRunAt(t, "completed")
	fifth.CheckRunID += 30
	release, held = fill(fourth, fifth)
	frontier = r.snapshot(t, head).frontier
	refusedID := capturedEvidenceRun(t).CheckRunID + 40
	if rr := deliverCheckRun(t, handler, refusedID, "refused"); rr.Code == 200 {
		t.Fatalf("the delivery whose change found no slot was answered %d, want it failed for the redelivery", rr.Code)
	}
	if snap := r.snapshot(t, head); snap.frontier != frontier {
		t.Fatal("the refused change wrote the head")
	}
	repo := head.Owner + "/" + head.Repo
	if n := r.store.refusals.count(repo, refusedSlotsFull); n != 1 {
		t.Fatalf("%d refusals counted for full slots, want one", n)
	}
	lines := loggedLines(r.logs, "ci evidence record refused")
	if len(lines) != 1 || lines[0]["refusal"] != refusedSlotsFull || lines[0]["sha"] != head.SHA || lines[0]["repo"] != repo {
		t.Fatalf("the refusal's lines: %v", lines)
	}
	release()
	if rr := deliverCheckRun(t, handler, refusedID, "redelivered"); rr.Code != 200 {
		t.Fatalf("the delivery again was answered %d, want it taken", rr.Code)
	}
	got = r.receive(t, durable, 3)
	committed = r.snapshot(t, head).source.Seq
	for i, want := range []uint64{held[0], held[1], committed} {
		if got[i].revision.Seq != want {
			t.Fatalf("revision %d is %d, want %d", i, got[i].revision.Seq, want)
		}
	}
	carried := false
	for _, run := range got[2].revision.Record.CheckRuns {
		carried = carried || uint64(run.ID) == refusedID
	}
	if !carried {
		t.Fatalf("the redelivered change's revision does not carry its run %d", refusedID)
	}
	assertNoHeadOwesAThird(t, r.evidence, writes)
}

// randomText is n characters random draws from 64 that JSON writes as they are, which deflate
// shrinks to no less than about three quarters of their bytes: text a record cannot compress away.
func randomText(random *rand.Rand, n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	text := make([]byte, n)
	for i := range text {
		text[i] = alphabet[random.IntN(len(alphabet))]
	}
	return string(text)
}

// assertRefusedBefore fails unless store refused one change of head before it committed, for
// reason: the refusal counted once and logged once, with a reason that names its bound, the head's
// state as it was at before, and the revisions stream holding published revisions, none of the
// refused change's.
func (r *revisionRig) assertRefusedBefore(t *testing.T, store *Store, head cievidence.Head, reason string, before headSnapshot, published uint64) {
	t.Helper()
	repo := head.Owner + "/" + head.Repo
	if n := store.refusals.count(repo, reason); n != 1 {
		t.Fatalf("%d refusals counted for %q, want one", n, reason)
	}
	lines := loggedLines(r.logs, "ci evidence record refused")
	if len(lines) != 1 || lines[0]["refusal"] != reason || lines[0]["sha"] != head.SHA || !strings.Contains(fmt.Sprint(lines[0]["reason"]), "bound") {
		t.Fatalf("the refusal's lines: %v", lines)
	}
	after := r.snapshot(t, head)
	if after.frontier != before.frontier || len(after.owed()) != len(before.owed()) || r.streamLastSeq(t) != published {
		t.Fatalf("the refused change moved the head to %d (was %d), owes %v (owed %v), stream at %d (was %d)",
			after.frontier, before.frontier, after.owed(), before.owed(), r.streamLastSeq(t), published)
	}
}

// A change whose record passes a bound, each counted on the record's bytes as stored (D7), is
// refused before it commits, with its reason, counted and logged, and nothing of it is published:
// the head owes no new revision. One record passes 384 KiB compressed with its output gone; another
// fits 384 KiB compressed and decompresses to more than 16 MiB, which no reader takes. A record that
// decompresses to exactly 16 MiB commits, and its revision goes out and decodes.
func TestARevisionOverTheBoundIsRefusedWithItsReason(t *testing.T) {
	t.Run("a record past 384 KiB compressed", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		observeEvidence(t, r.store, o)
		r.receive(t, durable, 1)
		before := r.awaitSnapshot(t, head, "the first revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		// 1,200 names of 512 random characters, about 460 KiB compressed, and no output to give way.
		random := rand.New(rand.NewPCG(8376, 1))
		runs := make([]contracts.CIObservation, 1200)
		for i := range runs {
			runs[i] = capturedEvidenceRun(t)
			runs[i].CheckRunID += uint64(i + 1)
			runs[i].CheckName = randomText(random, 512)
		}
		if _, err := r.writer.RecordRuns(t.Context(), runs); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("the change over the bound answered %v, want refused as too large", err)
		}
		r.assertRefusedBefore(t, r.writer.store, head, refusedRecordBound, before, 1)
	})
	t.Run("a record past 16 MiB decompressed, and one of exactly 16 MiB", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		run := evidenceRun(o)
		read := cievidence.ReadPoint{ReadAt: time.Date(2026, 12, 10, 12, 0, 0, 123456789, time.UTC)}
		// answer commits a read answer of the head whose one run's name is padded by pad characters,
		// which deflate shrinks to almost nothing. Each answer after the first joins its revision
		// and changes the run's name alone, so the record's other fields keep their lengths.
		answer := func(pad int) error {
			named := run
			named.Name += strings.Repeat("Z", pad)
			_, _, err := r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: head, Read: read, CheckRuns: []cievidence.CheckRun{named}})
			return err
		}
		// stored is the head's stored record as it decompresses, and its compressed size.
		stored := func() ([]byte, int) {
			_, frame := r.storedSource(t, head)
			compressed := frame.record
			record, err := inflateValue(compressed)
			if err != nil {
				t.Fatalf("the stored record of %s: %v", head, err)
			}
			return record, len(compressed)
		}
		if err := answer(0); err != nil {
			t.Fatal(err)
		}
		first := r.snapshot(t, head).source.Seq
		const exact = cievidence.DecodedRevisionBytes
		probe := exact - 64<<10
		if err := answer(probe); err != nil {
			t.Fatalf("the change to a record of about 16 MiB was refused: %v", err)
		}
		record, _ := stored()
		pad := probe + exact - len(record)
		if err := answer(pad); err != nil {
			t.Fatalf("the change to a record of exactly 16 MiB was refused: %v", err)
		}
		record, compressed := stored()
		if len(record) != exact || compressed > maxRecordBytes {
			t.Fatalf("the record decompresses to %d bytes from %d compressed, want %d from at most %d", len(record), compressed, exact, maxRecordBytes)
		}
		committed := r.snapshot(t, head)
		// The record one character longer decompresses to one byte past 16 MiB, and compressed it fits
		// 384 KiB.
		at := bytes.Index(record, []byte("ZZZZ"))
		if at < 0 {
			t.Fatal("the record holds no padded name")
		}
		longer, err := deflateValue(slices.Insert(record, at, 'Z'))
		if err != nil || len(longer) > maxRecordBytes {
			t.Fatalf("the record one character longer is %d bytes compressed (%v), want at most %d", len(longer), err, maxRecordBytes)
		}
		t.Logf("compressed: the record of %d bytes is %d, the record of %d bytes %d", exact, compressed, exact+1, len(longer))
		if err := answer(pad + 1); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("the change to a record past 16 MiB answered %v, want refused as too large", err)
		}
		r.assertRefusedBefore(t, r.writer.store, head, refusedDecodedBound, *committed, 0)

		// The record of 16 MiB is one a reader takes: its revision, which carries the three changes,
		// goes out first and decodes.
		r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
		got := r.receive(t, durable, 1)[0].revision
		if got.Seq != committed.source.Seq || got.LowestSeq != first || len(got.Record.CheckRuns) != 1 || len(got.Record.CheckRuns[0].Name) != len(run.Name)+pad {
			t.Fatalf("the revision of the record of 16 MiB covers %d to %d with %d runs, want %d to %d with the run of the padded name", got.LowestSeq, got.Seq, len(got.Record.CheckRuns), first, committed.source.Seq)
		}
		r.awaitSnapshot(t, head, "the revision of 16 MiB marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		if last := r.streamLastSeq(t); last != 1 {
			t.Fatalf("the stream stored %d revisions, want the one of the committed record", last)
		}
	})
}

// The bounds D16 sizes each stored value of the evidence bucket by, each with its key and its stored
// message's overhead: a sending state within maxSentValueBytes, a source series' own fields, beside
// its current record and its kept text, within maxSourceMetadataBytes, and an expiry receipt within
// maxReceiptBytes; and R4's bound of one revision's text, one NATS message, revisionMessageBytes.
const (
	maxSentValueBytes      = 8 << 10
	maxSourceMetadataBytes = 4 << 10
	maxReceiptBytes        = 4 << 10
	revisionMessageBytes   = 1 << 20
	// storedMessageOverhead is what a stream's file store adds to a message beside its subject,
	// headers and data: nats-server's fileStoreMsgSize, a 22-byte record header and an 8-byte hash.
	storedMessageOverhead = 22 + 8
)

// storedSize is the size of a stored message of subject, header and data bytes of data.
func storedSize(subject string, header natsgo.Header, data int) int {
	size := len(subject) + data + storedMessageOverhead
	if len(header) > 0 {
		size += len("NATS/1.0\r\n") + len("\r\n")
		for key, values := range header {
			for _, value := range values {
				size += len(key) + len(": ") + len(value) + len("\r\n")
			}
		}
	}
	return size
}

// largestLedger is a ledger of series with every count, transition, epoch and sequence at its
// largest, the longer setting and mode, two owed ranges, what it continues at its largest (the
// latest deadline, the largest sequence and two owed ranges), its peaks at their largest, the series
// it follows and the longest delta.
func largestLedger(series string) headLedger {
	const most = ^uint64(0)
	return headLedger{Series: series, Transition: most, Predecessor: most, Changes: most, Joined: most,
		Published: publishedCounts{most, most, most, most}, Failed: failedCounts{most, most, most, most, most}, Expired: most,
		Setting: settingOff, Epoch: most, Mode: modeJoining,
		Owed:      []owedRange{{most, most}, {most, most}},
		Continues: continued{Deadline: math.MaxInt64, Seq: most, Owed: []owedRange{{most, most}, {most, most}}},
		Peak:      peakOwed{Joining: math.MaxUint8, Sending: math.MaxUint8},
		After:     series,
		Delta:     ledgerDelta{Kind: transitionChange, Seq: most, Reason: failFullStream, Op: "0123456789abcdefghijklmnopqrstuv"}}
}

// Each stored value of the evidence bucket stays within its sized bound (D16), each counted on its
// bytes as stored, compressed (D7), its key and its stored message's overhead included: a source
// series that keeps a revision's frozen text beside its current record, each compressed near the
// 384 KiB record bound and each revision's text within R4's 1 MiB message, within 960 KiB; the
// fullest a source series gets, a kept revision's frozen text and the current revision's first-send
// text beside the record, with the sending state the first send began, at the largest record whose
// value fits 960 KiB, taken, and with one run more refused before commit with its reason; with every
// run, a value whose record and kept text fit and whose first-send text passes the bound refused with
// its reason; a sending state at its largest within 8 KiB; and a source series' own fields with the
// sending state it carries, at their largest, within 4 KiB, on a head whose names are as long as
// GitHub's. The fold's read of a stored value no writer of this build writes refuses it with its
// typed error and commits nothing over it: a value in the uncompressed form, one whose record does
// not decompress, one whose record decompresses past 16 MiB, and one whose record holds bytes after
// the end of its compressed stream.
func TestEveryEvidenceValueStaysWithinItsSizedBound(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	_, stop := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	r.receive(t, durable, 1)
	r.awaitSnapshot(t, head, "the first revision marked", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })
	stop()

	// Runs whose output is at its bound and random, which deflate shrinks to no less than about
	// three quarters, fill the compressed record to within a few runs of the record bound, and one
	// more run keeps that record's revision, frozen, beside the next. A sample of the runs, stamped
	// as the record keeps them and compressed, sizes how many fill it.
	random := rand.New(rand.NewPCG(8376, 2))
	full := capturedEvidenceRun(t)
	full.OutputTitle = ""
	id := full.CheckRunID
	made := func(n int) []contracts.CIObservation {
		runs := make([]contracts.CIObservation, n)
		for i := range runs {
			id++
			runs[i] = full
			runs[i].CheckRunID = id
			runs[i].OutputSummary = randomText(random, cievidence.OutputRunes)
		}
		return runs
	}
	runs := made(64)
	sample := make([]cievidence.CheckRun, len(runs))
	for i, run := range runs {
		sample[i] = evidenceRun(run)
		sample[i].Seq = 1 << 60
	}
	plain, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := deflateValue(plain)
	if err != nil {
		t.Fatal(err)
	}
	runs = append(runs, made((maxRecordBytes-16<<10)/(len(compressed)/len(sample)+1)-len(runs))...)
	if _, err := r.writer.RecordRuns(t.Context(), runs); err != nil {
		t.Fatalf("the change near the record bound: %v", err)
	}
	if _, err := r.writer.RecordRuns(t.Context(), made(1)); err != nil {
		t.Fatalf("the change that keeps the first: %v", err)
	}
	snap := r.snapshot(t, head)
	if snap.source.Kept == nil {
		t.Fatal("the second change kept no revision")
	}
	stored, frame := r.storedSource(t, head)
	record, kept := frame.record, frame.kept
	decoded, err := inflateValue(record)
	if err != nil {
		t.Fatal(err)
	}
	current, err := cievidence.EncodeRevision(snap.source.revision())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compressed: the record %d bytes (%d decompressed), the kept text %d, the current revision's text %d, the stored value %d",
		len(record), len(decoded), len(kept), len(current), len(stored.Data))
	if len(record) < maxRecordBytes*9/10 || len(kept) < maxRecordBytes*9/10 || len(record) > maxRecordBytes || len(decoded) > cievidence.DecodedRevisionBytes {
		t.Fatalf("the current record is %d bytes compressed (%d decompressed) and the kept text %d, want both near the record bound %d",
			len(record), len(decoded), len(kept), maxRecordBytes)
	}
	if !bytes.Equal(kept, snap.source.Kept.Text) || len(kept) > revisionMessageBytes || len(current) > revisionMessageBytes {
		t.Fatalf("the kept text is %d bytes and the current revision's %d, want each within one message of %d", len(kept), len(current), revisionMessageBytes)
	}
	if _, err := cievidence.DecodeRevision(cievidence.HeadSubject(head), kept); err != nil {
		t.Fatalf("the kept text is no revision a reader takes: %v", err)
	}
	if size := storedSize(stored.Subject, stored.Header, len(stored.Data)); size > maxEvidenceValueBytes {
		t.Fatalf("the source series with two texts is %d bytes stored, above %d", size, maxEvidenceValueBytes)
	}

	// At the edge of the stored-value bound: the server holds a write's header block and its data
	// together to the bucket's stored-value bound (its MaxMsgSize), so a value whose bytes fit
	// maxEvidenceValueBytes but whose write, with the fence's headers at their largest, does not is
	// one the server would refuse for its size. The store refuses it itself, before commit, with its
	// reason, and takes the value one byte shorter, whose write meets the bound exactly. The headers
	// the bound counts (headWriteHeader) are every header the write carried: the stored message's
	// headers less the ones the leader's read adds to its answer (Nats-Sequence, Nats-Stream,
	// Nats-Subject, Nats-Time-Stamp).
	var carried, counted []string
	for key := range stored.Header {
		switch key {
		case jetstream.SequenceHeader, jetstream.StreamHeader, jetstream.SubjectHeader, jetstream.TimeStampHeaer:
		default:
			carried = append(carried, key)
		}
	}
	for key, values := range headWriteHeader(head, 0) {
		counted = append(counted, key)
		if key != jetstream.ExpectedLastSubjSeqHeader && stored.Header.Get(key) != values[0] {
			t.Fatalf("the stored write carries %s %q, the bound counts %q", key, stored.Header.Get(key), values[0])
		}
	}
	slices.Sort(carried)
	slices.Sort(counted)
	if !slices.Equal(carried, counted) {
		t.Fatalf("the stored write carries the headers %v, the bound counts %v", carried, counted)
	}
	repo := head.Owner + "/" + head.Repo
	headers := headWriteHeaderBytes(head)
	edge := snap.source
	edge.Kept = &keptRevision{Seq: snap.source.Kept.Seq, LowestSeq: snap.source.Kept.LowestSeq}
	edgeRecord, _, err := recordBytes(&edge)
	if err != nil {
		t.Fatal(err)
	}
	fits := maxEvidenceValueBytes - headers - sourceHeaderBytes - len(edgeRecord)
	for _, row := range []struct {
		name    string
		kept    int
		refused bool
	}{
		{"a write of the value and its headers at the bound", fits, false},
		{"a value within the bound whose write with its headers passes it", fits + 1, true},
	} {
		value := edge
		value.Kept = &keptRevision{Seq: edge.Kept.Seq, LowestSeq: edge.Kept.LowestSeq, Text: bytes.Repeat([]byte{'k'}, row.kept)}
		before := r.store.refusals.count(repo, refusedValueBound)
		data, err := r.store.encodeEvidence(&value)
		size := sourceHeaderBytes + len(edgeRecord) + row.kept
		if size > maxEvidenceValueBytes {
			t.Fatalf("%s: the value is %d bytes, which passes the bound %d by itself", row.name, size, maxEvidenceValueBytes)
		}
		refusals := r.store.refusals.count(repo, refusedValueBound) - before
		if !row.refused {
			if err != nil || len(data) != size || size+headers != maxEvidenceValueBytes || refusals != 0 {
				t.Fatalf("%s: the store answered %d bytes, %v, with %d refusals, want the %d-byte value taken", row.name, len(data), err, refusals, size)
			}
			continue
		}
		if !errors.Is(err, bus.ErrTooLarge) || refusals != 1 || !strings.Contains(err.Error(), fmt.Sprintf("is %d bytes stored with the revision it keeps and %d of its write's headers", size, headers)) {
			t.Fatalf("%s: the store answered %v with %d refusals, want its stored-value bound's refusal naming %d bytes and %d of headers", row.name, err, refusals, size, headers)
		}
		if line := r.logs.Lines(`"refusal":"` + refusedValueBound + `"`); !strings.Contains(line, "ci evidence record refused") {
			t.Fatalf("%s: the store logged no refusal for the stored-value bound:\n%s", row.name, r.logs.String())
		}
	}

	// The fullest state: the kept revision owed while the current revision's first send began, so
	// the record and two frozen texts, with the sending state that send began. fullest(n) is it for
	// the record of the first n runs above, as the store would store it: the kept text the revision
	// of all but the last of those runs, the first-send text the revision of all of them, each as
	// cievidence.EncodeRevision writes it; framed is its stored size, part by part.
	fullest := func(n int) (evidenceValue, int) {
		value := snap.source
		value.Record.CheckRuns = slices.Clone(snap.source.Record.CheckRuns[:n])
		earlier := value
		earlier.Record.CheckRuns = value.Record.CheckRuns[:n-1]
		keptRev := earlier.revision()
		keptRev.Seq, keptRev.LowestSeq = snap.source.Kept.Seq, snap.source.Kept.LowestSeq
		keptText, err := cievidence.EncodeRevision(keptRev)
		if err != nil {
			t.Fatal(err)
		}
		sentText, err := cievidence.EncodeRevision(value.revision())
		if err != nil {
			t.Fatal(err)
		}
		sending := owedRange{value.LowestSeq, value.Seq}
		value.Kept = &keptRevision{Seq: snap.source.Kept.Seq, LowestSeq: snap.source.Kept.LowestSeq, Text: keptText}
		value.Sent = &sentValue{Kind: sentKind, Series: value.Series, Activated: snap.sent.Activated, Sending: &sending, Acked: snap.acked(), Ledger: snap.ledger()}
		value.SentText = sentText
		compressedRecord, _, err := recordBytes(&value)
		if err != nil {
			t.Fatal(err)
		}
		state, err := json.Marshal(value.Sent)
		if err != nil {
			t.Fatal(err)
		}
		compressedState, err := deflateValue(state)
		if err != nil {
			t.Fatal(err)
		}
		return value, sourceHeaderBytes + len(compressedRecord) + len(keptText) + len(compressedState) + len(sentText)
	}
	fitsBound := func(n int) bool {
		_, size := fullest(n)
		return size+headers <= maxEvidenceValueBytes
	}
	// The largest record that fits the fullest state, by halving: fitsBound(low) holds and
	// fitsBound(high) does not, until high is low's next.
	low, high := 2, len(snap.source.Record.CheckRuns)
	if !fitsBound(low) || fitsBound(high) {
		t.Fatalf("the fullest state fits the bound with %d runs: %t, with all %d: %t; want it to fit with the first and not with all", low, fitsBound(low), high, fitsBound(high))
	}
	for high-low > 1 {
		if middle := (low + high) / 2; fitsBound(middle) {
			low = middle
		} else {
			high = middle
		}
	}
	largestRuns := low
	largest, largestSize := fullest(largestRuns)
	largestRecord, largestDecoded, err := recordBytes(&largest)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the fullest state at its largest: a record of %d runs, %d bytes compressed (%d decompressed), the kept text %d, the first-send text %d, the value %d stored with %d of its write's headers, bound %d",
		largestRuns, len(largestRecord), largestDecoded, len(largest.Kept.Text), len(largest.SentText), largestSize, headers, maxEvidenceValueBytes)
	before := r.store.refusals.count(repo, refusedValueBound)
	data, err := r.store.encodeEvidence(&largest)
	if err != nil || len(data) != largestSize || r.store.refusals.count(repo, refusedValueBound) != before {
		t.Fatalf("the fullest state at its largest, %d bytes stored, was answered %d bytes, %v, want it taken whole", largestSize, len(data), err)
	}
	read, _, _, err := decodeHeadSource(head, leaderMessage{Subject: evidenceSubject(head, sourceKeyPrefix+largest.Series), Data: data})
	if err != nil || read.Kept == nil || !bytes.Equal(read.Kept.Text, largest.Kept.Text) || !bytes.Equal(read.SentText, largest.SentText) ||
		read.Sent == nil || !reflect.DeepEqual(*read.Sent, *largest.Sent) || !read.sendBegun() || len(read.Record.CheckRuns) != largestRuns {
		t.Fatalf("the fullest state at its largest does not read back part for part: %v", err)
	}
	for _, row := range []struct {
		name  string
		value func() (evidenceValue, int)
	}{
		{"the fullest state with one run more than its largest", func() (evidenceValue, int) { return fullest(largestRuns + 1) }},
		{"every run, whose record and kept text fit and whose first-send text passes the bound", func() (evidenceValue, int) {
			value := snap.source
			value.Record.CheckRuns = slices.Clone(snap.source.Record.CheckRuns)
			text, err := cievidence.EncodeRevision(value.revision())
			if err != nil {
				t.Fatal(err)
			}
			sending := owedRange{value.LowestSeq, value.Seq}
			value.Sent = &sentValue{Kind: sentKind, Series: value.Series, Activated: snap.sent.Activated, Sending: &sending, Acked: snap.acked(), Ledger: snap.ledger()}
			value.SentText = text
			if size := sourceHeaderBytes + len(record) + len(kept) + headers; size > maxEvidenceValueBytes {
				t.Fatalf("the record and the kept text alone are %d bytes with the write's headers, above %d: the row would not show the first-send text counted", size, maxEvidenceValueBytes)
			}
			return value, sourceHeaderBytes + len(record) + len(kept) + len(text)
		}},
	} {
		value, size := row.value()
		if size+headers <= maxEvidenceValueBytes {
			t.Fatalf("%s: the value is %d bytes with %d of its write's headers, within the bound %d", row.name, size, headers, maxEvidenceValueBytes)
		}
		before := r.store.refusals.count(repo, refusedValueBound)
		_, err := r.store.encodeEvidence(&value)
		if !errors.Is(err, bus.ErrTooLarge) || r.store.refusals.count(repo, refusedValueBound) != before+1 ||
			!strings.Contains(err.Error(), fmt.Sprintf("its current revision's first-send text %d", len(value.SentText))) {
			t.Fatalf("%s: the store answered %v, want its stored-value bound's refusal, counted, naming the first-send text of %d bytes", row.name, err, len(value.SentText))
		}
	}

	// The headers each head write carries, with its expected sequence at its longest.
	header := natsgo.Header{}
	for key, values := range stored.Header {
		header[key] = slices.Clone(values)
	}
	header.Set(jetstream.ExpectedLastSubjSeqHeader, "18446744073709551615")
	longest := cievidence.Head{Owner: strings.Repeat("o", 39), Repo: strings.Repeat("r", 100), SHA: strings.Repeat("f", 40)}
	header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, evidenceFilter(longest))

	most := ^uint64(0)
	sent, err := json.Marshal(sentValue{Kind: sentKind, Series: snap.source.Series, Activated: most, Sending: &owedRange{most, most},
		Failures: ^uint32(0), Failure: failFullStream, Acked: most, Ledger: largestLedger(snap.source.Series)})
	if err != nil {
		t.Fatal(err)
	}
	sentSize := storedSize(evidenceSubject(longest, sentKey), header, len(sent))
	if sentSize > maxSentValueBytes {
		t.Fatalf("the sending state at its largest is %d bytes stored, above %d", sentSize, maxSentValueBytes)
	}

	// The longest reason a source series asks a read for (sourceTransition, askForHeldRuns), and
	// the longest cause of an answer that read GitHub not whole (RecordUnreadable), each of whose
	// bytes JSON writes in six, in a record framed and compressed as the store stores it, beside the
	// sending state at its largest that a source series carries, compressed as it stores it.
	ask := slices.MaxFunc([]string{askUnknownHead, "check run held for a whole read", "differing completed observations",
		"commit status held for a whole read", askAfterExpiry, askGuarded, askWholeRead}, func(a, b string) int { return len(a) - len(b) })
	metadata, err := json.Marshal(evidenceValue{Kind: evidenceKind, Series: snap.source.Series, Seq: most, LowestSeq: most, Complete: true,
		Record: cievidence.Record{Head: longest}, Read: &cievidence.ReadPoint{Boundary: most, ReadAt: time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)},
		AskReason: ask, AnswersRead: true, Unreadable: strings.Repeat("<", maxUnreadableBytes),
		LegacyGuardAt: math.MaxInt64, LegacyGuardUnreadable: true,
		FirstSeq: most, BridgedAt: most, WholeReadAt: most, HoldAt: math.MaxInt64,
		Kept: &keptRevision{Seq: most, LowestSeq: most}, Ledger: largestLedger(snap.source.Series)})
	if err != nil {
		t.Fatal(err)
	}
	compressedMetadata, err := deflateValue(metadata)
	if err != nil {
		t.Fatal(err)
	}
	compressedSent, err := deflateValue(sent)
	if err != nil {
		t.Fatal(err)
	}
	metadataSize := storedSize(evidenceSubject(longest, sourceKeyPrefix+snap.source.Series), header, len(frameSource(sourceFrame{record: compressedMetadata, sending: compressedSent})))
	if metadataSize > maxSourceMetadataBytes {
		t.Fatalf("a source series' own fields at their largest are %d bytes stored, above %d", metadataSize, maxSourceMetadataBytes)
	}
	t.Logf("stored: the sending state at its largest %d bytes, a source series' own fields at their largest %d (%d in JSON)", sentSize, metadataSize, len(metadata))

	// An expiry receipt at its largest (expiredReceipt): the longest head, its times at their latest,
	// every sequence and count at its largest, two owed ranges, the transition it leaves out and the
	// ledger at its largest, framed and compressed as the store stores it (encodeReceipt).
	latest := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	receipt, err := encodeReceipt(&expiredReceipt{Kind: receiptKind, Series: snap.source.Series, Head: longest, LastChange: latest, ExpiredAt: latest,
		Seq: most, Revisions: []owedRange{{most, most}, {most, most}}, Count: 2,
		Excluded: &excludedTransition{Transition: most, Predecessor: most, Op: "0123456789abcdefghijklmnopqrstuv", Seq: most},
		Ledger:   largestLedger(snap.source.Series)})
	if err != nil {
		t.Fatal(err)
	}
	receiptSize := storedSize(evidenceSubject(longest, sourceKeyPrefix+snap.source.Series), header, len(receipt))
	if receiptSize > maxReceiptBytes {
		t.Fatalf("an expiry receipt at its largest is %d bytes stored, above %d", receiptSize, maxReceiptBytes)
	}
	t.Logf("stored: an expiry receipt at its largest %d bytes", receiptSize)

	// The fold's read of a value of a head's source key that no writer of this build writes.
	deflated := func(plain ...[]byte) []byte {
		var text []byte
		for _, part := range plain {
			compressed, err := deflateValue(part)
			if err != nil {
				t.Fatal(err)
			}
			text = append(text, compressed...)
		}
		return text
	}
	stream, err := r.js.Stream(t.Context(), evidenceStream)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range []struct {
		name string
		// value is the stored value of a source series of planted, whose record is valid.
		value func(valid []byte) []byte
		why   string
	}{
		{"a value in the uncompressed form", func(valid []byte) []byte { return valid }, "does not begin with the frame of a source series"},
		{"a value whose record does not decompress", func(valid []byte) []byte { return frameSource(sourceFrame{record: valid}) }, "its record does not decompress"},
		{"a value whose record decompresses past 16 MiB", func([]byte) []byte {
			return frameSource(sourceFrame{record: deflated(bytes.Repeat([]byte("Z"), cievidence.DecodedRevisionBytes+1))})
		}, fmt.Sprintf("its record decompresses to more than %d bytes", cievidence.DecodedRevisionBytes)},
		{"a value whose record holds bytes after the end of its compressed stream", func(valid []byte) []byte {
			return frameSource(sourceFrame{record: deflated(valid, valid)})
		}, "bytes after the end of its compressed stream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			planted := o
			planted.SHA = fmt.Sprintf("%040x", i+1)
			at := evidenceHead(planted)
			valid, err := json.Marshal(evidenceValue{Kind: evidenceKind, Series: "planted", Seq: 1, LowestSeq: 1, Record: cievidence.Record{Head: at},
				Ledger: headLedger{Series: "planted", Transition: 1, Changes: 1, Owed: []owedRange{{1, 1}}, Delta: ledgerDelta{Kind: transitionChange, Seq: 1, Op: "planted"}}})
			if err != nil {
				t.Fatal(err)
			}
			put, err := r.evidence.Put(t.Context(), evidencePrefix(at)+sourceKeyPrefix+"planted", row.value(valid))
			if err != nil {
				t.Fatal(err)
			}
			err = r.store.Record(t.Context(), planted)
			var refused *valueError
			if !errors.As(err, &refused) || !strings.Contains(refused.Reason, row.why) {
				t.Fatalf("the fold's read answered %v, want the value refused with its typed error because %s", err, row.why)
			}
			newest, err := stream.GetLastMsgForSubject(t.Context(), evidenceFilter(at))
			if err != nil || newest.Sequence != put {
				t.Fatalf("the head's newest write is %v (%v), want the planted value at %d, nothing written over it", newest, err, put)
			}
		})
	}

	t.Run("the largest carried-and-sparse set", testCarriedRowsWithinBound)
	t.Run("a carried row at the bound renews outside the refused commit", testCarriedRowBoundRefusal)
	t.Run("the bridged pull-request keys at the record bound", testBridgedPullsWithinBound)
	t.Run("the written key at its cap", testWrittenKeyAtItsCap)
}
