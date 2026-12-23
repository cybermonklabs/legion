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

type requestContextRig struct {
	t      *testing.T
	fake   *clocktest.Fake
	passes *SummaryPasses
	store  *Store
	logs   *logtest.Buffer
	hold   *heldWrite
}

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

func (r *requestContextRig) record(observation contracts.CIObservation) {
	r.t.Helper()
	if err := record(r.store, observation); err != nil {
		r.t.Fatalf("record %+v: %v", observation, err)
	}
}

func (r *requestContextRig) start() (context.CancelFunc, <-chan struct{}) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	r.t.Cleanup(cancel)
	done := StartSummaryLoop(ctx, r.store, &recPub{}, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.NewWithWriter("test", r.logs))
	r.fake.AwaitArmedAt(r.t, "the loop's first pass", loopStart.Add(loopTick))
	return cancel, done
}

func (r *requestContextRig) passHeldAt(at time.Time, what string) {
	r.t.Helper()
	RunSummaryLoopTo(r.t, r.fake, r.passes, at.Add(-time.Nanosecond))
	r.fake.AwaitArmedAt(r.t, what, at)
	r.fake.Set(at)
}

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

func (r *requestContextRig) wantCancelled(msg string) {
	r.t.Helper()
	if err := loggedError(r.logs, msg); err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		r.t.Errorf("the summary loop logged %q with the error %v, want %v:\n%s", msg, err, context.Canceled, r.logs.String())
	}
}

type heldWrite struct {
	op, key  string
	reached  chan context.Context
	release  chan struct{}
	released sync.Once
	returned chan error
}

func newHeldWrite(t *testing.T, op, key string) *heldWrite {
	w := &heldWrite{op: op, key: key, reached: make(chan context.Context, 1), release: make(chan struct{}), returned: make(chan error, 1)}
	t.Cleanup(w.let)
	return w
}

func (w *heldWrite) let() { w.released.Do(func() { close(w.release) }) }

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

type heldWriteKV struct {
	natsgo.KeyValue
	hold *heldWrite
}

func (kv *heldWriteKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &heldWriteJS{KeyValue: inner, hold: kv.hold}
}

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
