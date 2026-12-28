package census

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachCensusStepWhoseStoreCallTheDropLostAnswersTheLossAndTheNextStepRecovers(t *testing.T) {
	t.Parallel()
	const (
		leaderRead = "$JS.API.STREAM.MSG.GET.KV_" + bus.KnownSessionBucket
		streamRead = "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket
		clockWrite = "$KV." + bus.KnownSessionBucket + "." + clockKey
	)
	active := sessionKey("active")
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *stepLossRig)
	}{
		{"readClock at the step's start", func(t *testing.T, r *stepLossRig) {
			r.requireStep(t, "the first step")
			calls := r.stepLosing(t, "readClock", 1, leaderRead)
			requireEndsAtTheLoss(t, calls, "readClock")
			r.requirePaused(t, "read the census clock")
			r.requireStep(t, "the step after the lost read of the clock", "readClock", "writeClock")
			if !strings.Contains(r.logs.String(), "absence census settled again") {
				t.Fatalf("the step after the lost read of the clock did not settle again:\n%s", r.logs.String())
			}
		}},
		{"readClock fencing the publish", func(t *testing.T, r *stepLossRig) {
			r.requireStep(t, "the first step")
			calls := r.stepLosing(t, "readClock", 2, leaderRead)
			requireEndsAtTheLoss(t, calls, "readClock")
			if r.p.published.Load() != nil {
				t.Fatal("the step whose read of the clock before its publish was lost kept a report")
			}
			r.requireStep(t, "the step after the lost fence", "readClock", "writeClock", "load", "readClock")
		}},
		{"writeClock's update", func(t *testing.T, r *stepLossRig) {
			r.requireWindowGoesOn(t, 2, 1, clockWrite, "write the census clock")
		}},
		{"writeClock's read of the stored time", func(t *testing.T, r *stepLossRig) {
			r.requireWindowGoesOn(t, 2, 1, leaderRead, "write the census clock")
		}},
		{"writeClock's update of the machine facts", func(t *testing.T, r *stepLossRig) {
			later := time.Now().Add(time.Hour).UnixMilli()
			r.source.known = sessions{"active": {token: token("a"), machine: machines[1], updated: later, writtenAt: later}}
			r.requireWindowGoesOn(t, 1, 2, clockWrite, "store census machine facts")
		}},
		{"load", func(t *testing.T, r *stepLossRig) {
			calls := r.stepLosing(t, "load", 1, streamRead)
			requireEndsAtTheLoss(t, calls, "load")
			r.requirePaused(t, "read the census state")
			r.requireStep(t, "the step after the lost read of the state", "readClock", "writeClock", "load")
		}},
		{"put", func(t *testing.T, r *stepLossRig) {
			calls := r.stepLosing(t, "put", 1, "$KV."+bus.KnownSessionBucket+"."+active)
			if r.p.settled || r.p.published.Load() != nil {
				t.Fatalf("the step whose state write was lost settled (%t) or published; its calls: %v", r.p.settled, calls)
			}
			r.requirePaused(t, "write census state")
			next := r.requireStep(t, "the step after the lost state write", "readClock", "writeClock", "put")
			if !callOf(next, "put", active) {
				t.Fatalf("the step after the lost state write made %v, want the state write of %s sent again", next, active)
			}
			if mark := r.p.written[active]; mark.Unconfirmed {
				t.Fatalf("the record the step sent again is %+v, want it confirmed", mark)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newStepLossRig(t))
		})
	}
}

type stepLossRig struct {
	hold   *testnats.ReplyHold
	conn   *natsgo.Conn
	ctx    context.Context
	p      *Producer
	store  *recordingStore
	source *memorySource
	logs   *logtest.Buffer
}

func newStepLossRig(t *testing.T) *stepLossRig {
	t.Helper()
	knownBucket(t, natsgo.KeyValueConfig{History: 1, TTL: 30 * 24 * time.Hour})
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client := bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
	ctx := testwait.Context(t)
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket through the hold: %v", err)
	}
	logs := &logtest.Buffer{}
	p := New(metrics.New(), slog.New(slog.NewTextHandler(logs, nil)), Config{Enabled: true, Machines: machines})
	store := &recordingStore{hold: hold, knownBucketStore: &knownBucketStore{
		bucket: func() (bus.KeyValue, bool) { return kv, true },
		rows:   func(func(string, session.CensusRow)) {},
	}}
	source := &memorySource{observation: continuity{Sessions: 1, Known: 1, CaughtUp: true}, known: sessions{"active": {token: token("a")}}}
	p.store, p.source = store, source
	return &stepLossRig{hold: hold, conn: client.Connection(), ctx: ctx, p: p, store: store, source: source, logs: logs}
}

func (r *stepLossRig) requireStep(t *testing.T, what string, want ...string) []storeCall {
	t.Helper()
	before := r.p.published.Load()
	r.store.calls = nil
	r.p.step(r.ctx)
	calls := r.store.calls
	at := 0
	for _, call := range calls {
		if call.err != nil {
			t.Fatalf("%s: its %s answered %v; its calls: %v", what, call.method, call.err, calls)
		}
		if at < len(want) && call.method == want[at] {
			at++
		}
	}
	if at < len(want) {
		t.Fatalf("%s made %v, want %v among them in that order", what, calls, want)
	}
	report := r.p.published.Load()
	if report == nil || before != nil && report.capture == before.capture {
		t.Fatalf("%s published no report of its own; its calls: %v\n%s", what, calls, r.logs.String())
	}
	return calls
}

func (r *stepLossRig) stepLosing(t *testing.T, method string, nth int, prefix string) []storeCall {
	t.Helper()
	loss := &storeLoss{method: method, nth: nth, prefix: prefix, held: make(chan *testnats.HeldReplies, 1), answered: make(chan error, 1)}
	r.store.calls, r.store.loss = nil, loss
	done := make(chan []storeCall, 1)
	go func() {
		r.p.step(r.ctx)
		done <- r.store.calls
	}()
	held := testwait.UntilBeforeAnswer(t, "the step makes its call of "+method+" on "+prefix, "the step", done, func() (*testnats.HeldReplies, bool) {
		select {
		case held := <-loss.held:
			return held, true
		default:
			return nil, false
		}
	})
	testwait.Receive(t, "the hold to withhold the reply of the step's "+method+" on "+prefix, held.Withheld())
	r.hold.Cut()
	if err := testwait.Receive(t, "the answer of the step's "+method+" once the drop lost its reply", loss.answered); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the step's %s answered %v, want bus.ErrRequestLostWithConnection", method, err)
	}
	r.hold.Restore()
	calls := testwait.Receive(t, "the step to end", done)
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	r.store.loss = nil
	return calls
}

func (r *stepLossRig) requirePaused(t *testing.T, what string) {
	t.Helper()
	line := r.logs.Lines("absence census paused: could not " + what)
	if !strings.Contains(line, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the step logged no pause naming %q and the loss:\n%s", what, r.logs.String())
	}
}

func (r *stepLossRig) requireWindowGoesOn(t *testing.T, lostStep, nth int, prefix, paused string) {
	t.Helper()
	for step := 1; step < lostStep; step++ {
		r.requireStep(t, "a step before the lost clock write")
	}
	calls := r.stepLosing(t, "writeClock", nth, prefix)
	requireEndsAtTheLoss(t, calls, "writeClock")
	r.requirePaused(t, paused)
	_, _, window := r.p.clock.totals()
	r.requireStep(t, "the step after the lost clock write", "readClock", "writeClock")
	report := r.p.published.Load()
	if report.cause != causeFirst || report.start != window || strings.Contains(r.logs.String(), "absence census starts its window again") {
		t.Fatalf("the step after the lost clock write published a window that starts at %d for %s, want the window the lost write went on, at %d for %s:\n%s",
			report.start, report.cause, window, causeFirst, r.logs.String())
	}
}

func requireEndsAtTheLoss(t *testing.T, calls []storeCall, method string) {
	t.Helper()
	if len(calls) == 0 {
		t.Fatalf("the step made no store call, want its %s to answer the loss", method)
	}
	last := calls[len(calls)-1]
	if last.method != method || !errors.Is(last.err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the step made %v, want it to end at its %s that answered the loss", calls, method)
	}
}

func callOf(calls []storeCall, method, key string) bool {
	for _, call := range calls {
		if call.method == method && call.key == key && call.err == nil {
			return true
		}
	}
	return false
}

type recordingStore struct {
	*knownBucketStore
	hold  *testnats.ReplyHold
	loss  *storeLoss
	calls []storeCall
}

type storeLoss struct {
	method, prefix string
	nth, seen      int
	held           chan *testnats.HeldReplies
	answered       chan error
}

type storeCall struct {
	method, key string
	err         error
}

func (s *recordingStore) call(method, key string, call func() error) {
	loss := s.loss
	losing := false
	if loss != nil && loss.method == method {
		loss.seen++
		if losing = loss.seen == loss.nth; losing {
			loss.held <- s.hold.Hold(loss.prefix)
		}
	}
	err := call()
	s.calls = append(s.calls, storeCall{method: method, key: key, err: err})
	if losing {
		loss.answered <- err
	}
}

func (s *recordingStore) readClock(ctx context.Context) (clock clockEntry, err error) {
	s.call("readClock", clockKey, func() error {
		clock, err = s.knownBucketStore.readClock(ctx)
		return err
	})
	return clock, err
}

func (s *recordingStore) writeClock(ctx context.Context, expected uint64, record clockRecord) (clock clockEntry, err error) {
	s.call("writeClock", clockKey, func() error {
		clock, err = s.knownBucketStore.writeClock(ctx, expected, record)
		return err
	})
	return clock, err
}

func (s *recordingStore) load(ctx context.Context) (marks map[string]storedMark, err error) {
	s.call("load", "", func() error {
		marks, err = s.knownBucketStore.load(ctx)
		return err
	})
	return marks, err
}

func (s *recordingStore) put(ctx context.Context, clock uint64, key string, record absenceRecord) (err error) {
	s.call("put", key, func() error {
		err = s.knownBucketStore.put(ctx, clock, key, record)
		return err
	})
	return err
}
