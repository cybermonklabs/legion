package census

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A step of the census (Producer.step) whose store call the drop of its connection lost answers the
// loss by ending, paused, and the next step, which Producer.Run starts a tick after the last
// whatever that one did, recovers through the producer's own state. Each row runs the producer's
// steps over the store through a hold (censusLossRig), and loses the reply of one call of one step
// with its connection; the row then makes the next step as Run makes it:
//
//   - the step's read of the clock: the step makes no other call and pauses, and the next step reads
//     the clock again and settles;
//   - the read of the clock that fences the publish: the step drops its report, and the next step
//     reads the clock again, the state with it, and publishes;
//   - the clock write's update and its read of the stored time, at the step's clock write and at its
//     write of the machine facts: the step keeps the write as attempted, and the next step takes the
//     clock it reads, the one the lost write landed, as that write landing, so the window goes on;
//   - the read of the bucket's state: the step leaves the population unread, and the next step reads
//     the state again;
//   - a state write: the step keeps the record unconfirmed, and the next step sends it again.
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
			r.source.known = sessions{"active": {token: token("a"), machine: machines[1], updated: time.Now().Add(time.Hour).UnixMilli(), writtenAt: time.Now().Add(time.Hour).UnixMilli()}}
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

// stepLossRig is a producer whose steps run over the census store of a censusLossRig, through
// recordingStore, with a source of one active session.
type stepLossRig struct {
	*censusLossRig
	p      *Producer
	store  *recordingStore
	source *memorySource
	logs   *logtest.Buffer
}

func newStepLossRig(t *testing.T) *stepLossRig {
	t.Helper()
	r := newCensusLossRig(t)
	logs := &logtest.Buffer{}
	p := New(metrics.New(), slog.New(slog.NewTextHandler(logs, nil)), Config{Enabled: true, Machines: machines})
	store := &recordingStore{knownBucketStore: r.store, hold: r.hold}
	source := &memorySource{observation: continuity{Sessions: 1, Known: 1, CaughtUp: true}, known: sessions{"active": {token: token("a")}}}
	p.store, p.source = store, source
	return &stepLossRig{censusLossRig: r, p: p, store: store, source: source, logs: logs}
}

// requireStep runs one step, as Producer.Run runs each, and requires it to publish a settled
// report with each store call answered, among them the calls want names, in that order.
func (r *stepLossRig) requireStep(t *testing.T, what string, want ...string) []storeCall {
	t.Helper()
	r.store.calls = nil
	r.p.step(r.ctx)
	calls := r.store.calls
	for _, call := range calls {
		if call.err != nil {
			t.Fatalf("%s: its %s answered %v; its calls: %v", what, call.method, call.err, calls)
		}
	}
	at := 0
	for _, call := range calls {
		if at < len(want) && call.method == want[at] {
			at++
		}
	}
	if at < len(want) {
		t.Fatalf("%s made %v, want %v among them in that order", what, calls, want)
	}
	if r.p.published.Load() == nil {
		t.Fatalf("%s published no report; its calls: %v\n%s", what, calls, r.logs.String())
	}
	return calls
}

// stepLosing runs one step whose nth call of method, counted from the step's start, loses its
// reply on prefix with its connection: the hold withholds that reply and is cut once it has, and
// restored once the call has answered, which must be the loss (bus.ErrRequestLostWithConnection).
// It answers the store calls the step made, once the step has ended and the client has
// reconnected.
func (r *stepLossRig) stepLosing(t *testing.T, method string, nth int, prefix string) []storeCall {
	t.Helper()
	loss := &storeLoss{method: method, nth: nth, prefix: prefix, held: make(chan *testnats.HeldReplies, 1), answered: make(chan error, 1)}
	r.store.calls, r.store.loss = nil, loss
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.p.step(r.ctx)
	}()
	held := testwait.Until(t, "the step to make its call of "+method+" on "+prefix, func() (*testnats.HeldReplies, bool) {
		select {
		case held := <-loss.held:
			return held, true
		case <-done:
			t.Fatalf("the step ended before its call of %s; its calls: %v", method, r.store.calls)
		default:
		}
		return nil, false
	})
	testwait.Receive(t, "the hold to withhold the reply of the step's "+method+" on "+prefix, held.Withheld())
	r.hold.Cut()
	requireLost(t, "the step's "+method, testwait.Receive(t, "the answer of the step's "+method+" once the drop lost its reply", loss.answered))
	r.hold.Restore()
	testwait.Receive(t, "the step to end", done)
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	r.store.loss = nil
	return r.store.calls
}

// requirePaused requires the step to have answered its loss with the census paused, logged once
// naming what it could not do and the loss.
func (r *stepLossRig) requirePaused(t *testing.T, what string) {
	t.Helper()
	line := r.logs.Lines("absence census paused: could not " + what)
	if !strings.Contains(line, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the step logged no pause naming %q and the loss:\n%s", what, r.logs.String())
	}
}

// requireWindowGoesOn runs steps until the one that makes the clock write whose answer the row
// loses, the nth writeClock of step lostStep, on prefix, and requires the step after it to take
// the clock it reads, the record the lost write landed, as that write landing: its window and the
// cause it started for are the ones before the loss, and nothing starts it again.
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

// requireEndsAtTheLoss requires calls, a step's, to end at the call of method that answered the
// loss: the step makes no store call after it.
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

// callOf reports whether calls hold a call of method on key that answered.
func callOf(calls []storeCall, method, key string) bool {
	for _, call := range calls {
		if call.method == method && call.key == key && call.err == nil {
			return true
		}
	}
	return false
}

// recordingStore is the census store a producer's steps run over, which records each call and its
// answer, and holds the reply of the call a storeLoss names.
type recordingStore struct {
	*knownBucketStore
	hold  *testnats.ReplyHold
	loss  *storeLoss
	calls []storeCall
}

// storeLoss names the call of a step whose reply the hold withholds: the nth call of method, held
// on prefix. held carries the hold as the call starts, answered the call's answer.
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
