package cistore

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read request's create (askOwedReads) that the summary loop's pass holds in flight ends with the
// loop's context: its context reports the cancel the moment the cancel returns, the bucket holds
// no read request once the create is let go, and the loop logs the request not written, naming
// the cancel. The record waits on a run's end, so the pass at heldAfter past its last event writes
// the request.
func TestAReadRequestWriteEndsWithTheSummaryLoopsContext(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r := newRequestContextRig(t, false, "create", readKey(h.owner, h.repo, h.number, h.sha))
	r.record(h.check("deploy", 9701, "in_progress", "", "2026-09-07T03:00:00Z"))
	st := cachedAsStored(t, r.store, h)
	cancel, done := r.start()

	r.passHeldAt(gridInstant(loopStart, loopTick, st.LastEventAt+heldAfter.Milliseconds()), "the loop's pass at the record's held line")
	sampled := r.endLoopWhileHeld(cancel, done)

	if !errors.Is(sampled, context.Canceled) {
		t.Errorf("the held read request's create reported %v the moment the summary loop's context ended, want %v", sampled, context.Canceled)
	}
	if entry, held := readRequestOf(t, r.store, h); held {
		t.Errorf("the bucket holds the read request at revision %d after the summary loop's context ended under its create, want none", entry.Revision())
	}
	r.wantCancelled("checks read request not written")
}

// A verify request's put (ask) that the summary loop's pass holds in flight ends with the loop's
// context: its context reports the cancel the moment the cancel returns, the bucket holds no
// verify request once the put is let go, and the loop logs the request not written, naming the
// cancel. With verify on, the pass at a ready record's debounce claims it and writes the claim's
// request (settle).
func TestAVerifyRequestWriteEndsWithTheSummaryLoopsContext(t *testing.T) {
	t.Parallel()
	r := newRequestContextRig(t, true, "put", verifyKeyPrefix+"."+verifyRecordKey)
	readyHead(t, r.store)
	st, _ := recordRunsStored(t, r.store)
	cancel, done := r.start()

	r.passHeldAt(gridInstant(loopStart, loopTick, st.LastEventAt+loopDebounce.Milliseconds()), "the loop's pass at the record's debounce")
	sampled := r.endLoopWhileHeld(cancel, done)

	if !errors.Is(sampled, context.Canceled) {
		t.Errorf("the held verify request's put reported %v the moment the summary loop's context ended, want %v", sampled, context.Canceled)
	}
	if revision, held := heldRequest(t, r.store); held {
		t.Errorf("the bucket holds the verify request at revision %d after the summary loop's context ended under its put, want none", revision)
	}
	r.wantCancelled("checks verify request not written")
}

// The delete of the summary loop's own verify request (dropWait, dropRequest) that a pass holds in
// flight ends with the loop's context: its context reports the cancel the moment the cancel
// returns, the bucket still holds the request at its revision once the delete is let go, and the
// store logs the request not deleted, naming the cancel. The pass at a ready record's debounce
// claims it and writes its request; a run that starts then moves the record's generation, so the
// claim the request was written for is gone, and the loop's look at the record a tick on deletes
// the request (checkVerify).
func TestAVerifyRequestDeleteEndsWithTheSummaryLoopsContext(t *testing.T) {
	t.Parallel()
	r := newRequestContextRig(t, true, "delete", verifyKeyPrefix+"."+verifyRecordKey)
	readyHead(t, r.store)
	st, _ := recordRunsStored(t, r.store)
	cancel, done := r.start()

	dueAt := gridInstant(loopStart, loopTick, st.LastEventAt+loopDebounce.Milliseconds())
	RunSummaryLoopAt(t, r.fake, r.passes, dueAt, "the loop's pass at the record's debounce")
	requested := storedRequest(t, r.store)
	r.record(recordRunsCheck("deploy", 2, "in_progress", "", "2026-11-22T00:06:00Z"))
	waitCacheChecks(t, r.store, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
	r.passHeldAt(dueAt.Add(loopTick), "the loop's look at the record after its claim")
	sampled := r.endLoopWhileHeld(cancel, done)

	if !errors.Is(sampled, context.Canceled) {
		t.Errorf("the held verify request's delete reported %v the moment the summary loop's context ended, want %v", sampled, context.Canceled)
	}
	if revision, held := heldRequest(t, r.store); !held || revision != requested {
		t.Errorf("the bucket holds the verify request at revision %d (held %t) after the summary loop's context ended under its delete, want it still at %d", revision, held, requested)
	}
	r.wantCancelled("checks verify request not deleted")
}

// requestContextRig is a store on a fake standing at loopStart, whose bucket's jetstream handle
// holds one write (heldWrite), and the log the store and its summary loop write to: a delete the
// loop gives up logs through the store's own logger (dropRequest), which openStore gives no test
// a way to read.
type requestContextRig struct {
	t      *testing.T
	fake   *clocktest.Fake
	passes *SummaryPasses
	store  *Store
	logs   *logtest.Buffer
	hold   *heldWrite
}

// newRequestContextRig opens the rig's store, with verify on or off, and holds each of the store's
// writes that is op ("create", "put" or "delete") of key until the rig releases it (heldWrite).
func newRequestContextRig(t *testing.T, verify bool, op, key string) *requestContextRig {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	r := &requestContextRig{t: t, fake: clocktest.New(loopStart), passes: &SummaryPasses{}, logs: &logtest.Buffer{}, hold: newHeldWrite(t, op, key)}
	store, err := Open(t.Context(), conn, logging.NewWithWriter("test", r.logs),
		WithReplicas(1), WithTTL(time.Hour), WithClock(r.fake), WithVerify(verify), WithSummaryObserver(r.passes))
	if err != nil {
		t.Fatalf("open cistore: %v", err)
	}
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("cache not ready: %v", err)
	}
	useKV(t, store, &heldWriteKV{KeyValue: store.watcher.KV().Legacy(), hold: r.hold})
	r.store = store
	return r
}

// record records observation on the rig's store, failing the test on an error.
func (r *requestContextRig) record(observation contracts.CIObservation) {
	r.t.Helper()
	if err := record(r.store, observation); err != nil {
		r.t.Fatalf("record %+v: %v", observation, err)
	}
}

// start runs the store's summary loop at loopDebounce and loopTick on a context of its own, which
// carries no deadline: under a deadline the bus sends the write under a standard library context
// made from the store's, whose end follows the loop's only on a goroutine of its own
// (bus.writtenWithin). It returns once the loop has armed its first pass.
func (r *requestContextRig) start() (context.CancelFunc, <-chan struct{}) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	r.t.Cleanup(cancel)
	done := StartSummaryLoop(ctx, r.store, &recPub{}, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.NewWithWriter("test", r.logs))
	r.fake.AwaitArmedAt(r.t, "the loop's first pass", loopStart.Add(loopTick))
	return cancel, done
}

// passHeldAt runs the loop through each pass it arms before at, and then moves the fake onto at
// once the loop has armed it, without waiting for that pass to end: the pass there holds the write.
func (r *requestContextRig) passHeldAt(at time.Time, what string) {
	r.t.Helper()
	RunSummaryLoopTo(r.t, r.fake, r.passes, at.Add(-time.Nanosecond))
	r.fake.AwaitArmedAt(r.t, what, at)
	r.fake.Set(at)
}

// endLoopWhileHeld waits for the held write, ends the loop's context with cancel while the fake
// still stands short of the write's RecordWait, and answers what the write's context reported the
// moment cancel returned. It then lets the write go and waits for it, and the loop, to return.
func (r *requestContextRig) endLoopWhileHeld(cancel context.CancelFunc, done <-chan struct{}) error {
	r.t.Helper()
	held := testwait.Receive(r.t, "the summary loop's "+r.hold.op+" of "+r.hold.key+" to be held", r.hold.reached)
	cancel()
	sampled := held.Err()
	r.hold.let()
	testwait.Receive(r.t, "the held "+r.hold.op+" of "+r.hold.key+" to return", r.hold.returned)
	testwait.Receive(r.t, "the summary loop to end", done)
	return sampled
}

// wantCancelled fails the test unless the rig's log holds the warning msg naming the loop's
// context's end as its error.
func (r *requestContextRig) wantCancelled(msg string) {
	r.t.Helper()
	if err := loggedError(r.logs, msg); err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		r.t.Errorf("the summary loop logged %q with the error %v, want %v:\n%s", msg, err, context.Canceled, r.logs.String())
	}
}

// heldWrite holds each of a store's writes that is op of key before the bucket's jetstream handle
// sends it, until release: it hands the context the first such write was given to reached, then,
// once released, sends the write under that same context and hands its answer to returned. A
// proxy's hold (testnats.Proxy.Withhold) would not do, since it forwards a request already on the
// wire when released, whatever its context says by then.
type heldWrite struct {
	op, key  string
	reached  chan context.Context
	release  chan struct{}
	released sync.Once
	returned chan error
}

// newHeldWrite is a held write of op of key, which the test's end releases.
func newHeldWrite(t *testing.T, op, key string) *heldWrite {
	w := &heldWrite{op: op, key: key, reached: make(chan context.Context, 1), release: make(chan struct{}), returned: make(chan error, 1)}
	t.Cleanup(w.let)
	return w
}

// let releases the held write; a second call does nothing.
func (w *heldWrite) let() { w.released.Do(func() { close(w.release) }) }

// holdWrite holds send, a write of op of key sent under ctx, until w is released when it is w's
// write, and sends it at once otherwise.
func holdWrite[T any](ctx context.Context, w *heldWrite, op, key string, send func() (T, error)) (T, error) {
	if op != w.op || key != w.key {
		return send()
	}
	select {
	case w.reached <- ctx:
	default:
	}
	<-w.release
	value, err := send()
	select {
	case w.returned <- err:
	default:
	}
	return value, err
}

// heldWriteKV is the bucket's legacy handle as it is, whose jetstream twin holds w's write: the
// store sends a write under its caller's context through the jetstream handle (useKV).
type heldWriteKV struct {
	natsgo.KeyValue
	hold *heldWrite
}

func (kv *heldWriteKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &heldWriteJS{KeyValue: inner, hold: kv.hold}
}

// heldWriteJS is heldWriteKV's jetstream twin: its creates, puts and deletes go through holdWrite.
type heldWriteJS struct {
	jetstream.KeyValue
	hold *heldWrite
}

func (j *heldWriteJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return holdWrite(ctx, j.hold, "create", key, func() (uint64, error) { return j.KeyValue.Create(ctx, key, value, opts...) })
}

func (j *heldWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return holdWrite(ctx, j.hold, "put", key, func() (uint64, error) { return j.KeyValue.Put(ctx, key, value) })
}

func (j *heldWriteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	_, err := holdWrite(ctx, j.hold, "delete", key, func() (struct{}, error) { return struct{}{}, j.KeyValue.Delete(ctx, key, opts...) })
	return err
}
