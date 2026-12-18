package intake

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A gap found while intake runs (case 1: a rank update remakes the durable; case 2: the fetch
// remakes it) holds the Dispatch fetch at the repair's gate: the repaired events apply before the
// event the new durable delivers after the gap.
func TestAGapFoundMidRunAppliesItsRepairedEventsFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		setProjects bool
	}{{"case-1-set-rank-projects", true}, {"case-2-fetch-remakes", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testMidRunGap(t, tc.setProjects)
		})
	}
}

func testMidRunGap(t *testing.T, setProjects bool) {
	t.Helper()
	ctx := t.Context()
	r := newLossRig(t)
	r.spec.ReceiveHeartbeat = 500 * time.Millisecond
	gate := r.h.held()
	r.spec.ReadDispatchLog = gate.read
	consumers := r.open(t)
	run := startRun(t, consumers, seqWrites())
	defer gate.open()
	r.publishEvents(t, "CAPTURE-3", 1, 1)
	waitDelivered(t, r.stream, r.name)
	testwait.Eventually(t, "the first event was checkpointed", func() bool { return storedStreamSeq(t, r.pool, r.name) == 1 })

	// Keep the receiver from remaking the missing durable until the loss is in the stream.
	var setter chan error
	var four uint64
	func() {
		consumers.mu.Lock()
		defer consumers.mu.Unlock()
		if setProjects {
			setter = make(chan error, 1)
			started := make(chan struct{})
			go func() { close(started); setter <- consumers.SetRankProjects(ctx, []string{"OTH"}) }()
			<-started
		}
		r.lose(t, r.name, func() uint64 {
			r.publishEvents(t, "CAPTURE-3", 2, 3)
			four = r.publishEvents(t, "CAPTURE-3", 4, 4).Sequence
			return four
		})
	}()
	if setter != nil {
		select {
		case err := <-setter:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
			t.Fatal("SetRankProjects did not return")
		}
	}
	gate.waitHeld(t)
	run.stillRunning(t, "finding the gap")
	// The fetch parks on the repair's gate (fetchParkedLine) before the read is released, and
	// from then on nothing is fetched until the repair opens the gate. A fetch that does not wait
	// on the gate delivers event 4 instead; either ends the wait, and the delivery decides.
	testwait.Eventually(t, "the Dispatch fetch parked on the repair's gate, or event 4 delivered", func() bool {
		return logLine(r.logs.String(), fetchParkedLine, "consumer="+r.name) != "" || delivered(t, r) >= four
	})
	run.stillRunning(t, "the repair was held")
	if got := delivered(t, r); got >= four {
		t.Fatalf("event 4 was fetched while repair was held: the durable delivered through stream sequence %d", got)
	}
	gate.open()
	testwait.Eventually(t, "events 2 and 3 before event 4", func() bool { return len(writeHandlers(t, r.pool)) == 4 })
	if got, want := writeHandlers(t, r.pool), numbers(1, 4); !slices.Equal(got, want) {
		t.Fatalf("applied %v, want %v", got, want)
	}
	var epochs int
	if err := r.pool.QueryRow(ctx, `select count(*) from intake_epochs where consumer = $1`, r.name).Scan(&epochs); err != nil || epochs != 2 {
		t.Fatalf("epochs=%d err=%v, want two", epochs, err)
	}
	run.stillRunning(t, "the repair")
}

// A rank update (SetRankProjects) that finds the Dispatch durable lost while the fetch is starting
// cannot have that fetch deliver from the durable it makes again: JetStream pulls by name, so a
// fetch started on the old handle after the new durable exists would deliver event 9, past the
// gap, before its repair. The fetch starts under the mutex the rank update takes, so the update
// waits for it, finds its stop and stops it. The old handle's Consume here is held at its start,
// and its return is held until it delivers a message, or for two seconds.
func TestARankUpdateWhileTheFetchStartsLeavesTheNewDurableToItsRepair(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newLossRig(t)
	r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	gate := r.h.held()
	r.spec.ReadDispatchLog = gate.read
	consumers := r.open(t)
	held := &heldConsume{Consumer: consumers.durables[dispatchDurable].consumer, entered: make(chan struct{}), release: make(chan struct{})}
	consumers.durables[dispatchDurable].consumer = held
	run := startRun(t, consumers, seqWrites())
	defer gate.open()
	select {
	case <-held.entered:
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatal("the fetch did not start")
	}
	r.lose(t, r.name, func() uint64 {
		r.publishEvents(t, "CAPTURE-3", 4, 8)
		return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
	})
	setter := make(chan error, 1)
	go func() { setter <- consumers.SetRankProjects(ctx, []string{"OTH"}) }()
	select {
	case err := <-setter:
		setter <- err
	case <-time.After(2 * time.Second):
	}
	close(held.release)
	if err := testwait.Receive(t, "the rank update", setter); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the Dispatch fetch parked on the repair's gate, or event 9 applied", func() bool {
		return logLine(r.logs.String(), fetchParkedLine, "consumer="+r.name) != "" || slices.Contains(writeHandlers(t, r.pool), "9")
	})
	if got := writeHandlers(t, r.pool); !slices.Equal(got, numbers(1, 3)) {
		t.Fatalf("applied %v while the repair was held, want events 1 to 3: event 9 was fetched past its gap", got)
	}
	run.stillRunning(t, "the repair was held")
	gate.open()
	testwait.Eventually(t, "the gap repaired and event 9 applied", func() bool { return len(writeHandlers(t, r.pool)) == 9 })
	waitDelivered(t, r.stream, r.name)
	if got := writeHandlers(t, r.pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want events 1 to 9 once, in order", got)
	}
}

// heldConsume is a durable's handle whose first Consume waits, after closing entered, until
// release is closed, then starts the real fetch and returns once the fetch handled a message, or
// after two seconds. Every later Consume is the handle's own.
type heldConsume struct {
	jetstream.Consumer
	entered, release chan struct{}
	first            sync.Once
}

func (h *heldConsume) Consume(handler jetstream.MessageHandler, opts ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	first := false
	h.first.Do(func() { first = true })
	if !first {
		return h.Consumer.Consume(handler, opts...)
	}
	close(h.entered)
	<-h.release
	handled := make(chan struct{})
	var once sync.Once
	consuming, err := h.Consumer.Consume(func(message jetstream.Msg) {
		handler(message)
		once.Do(func() { close(handled) })
	}, opts...)
	if err == nil {
		select {
		case <-handled:
		case <-time.After(2 * time.Second):
		}
	}
	return consuming, err
}

// delivered is the stream sequence the Dispatch durable has delivered through, 0 while it cannot
// be read.
func delivered(t *testing.T, r *lossRig) uint64 {
	t.Helper()
	item, err := r.stream.Consumer(t.Context(), r.name)
	if err != nil {
		return 0
	}
	info, err := item.Info(t.Context())
	if err != nil {
		return 0
	}
	return info.Delivered.Stream
}

// consumersRun is consumers' Run on a goroutine of its own.
type consumersRun struct {
	done chan struct{}
	err  error
}

// startRun runs consumers with handlers until the test ends, which fails if Run failed.
func startRun(t *testing.T, consumers *Consumers, handlers ...Handler) *consumersRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	run := &consumersRun{done: make(chan struct{})}
	go func() { run.err = consumers.Run(ctx, handlers...); close(run.done) }()
	t.Cleanup(func() {
		cancel()
		<-run.done
		if run.err != nil {
			t.Errorf("Run: %v", run.err)
		}
	})
	return run
}

// stillRunning fails the test if Run has returned, during what names.
func (run *consumersRun) stillRunning(t *testing.T, during string) {
	t.Helper()
	select {
	case <-run.done:
		t.Fatalf("Run returned during %s: %v", during, run.err)
	default:
	}
}
