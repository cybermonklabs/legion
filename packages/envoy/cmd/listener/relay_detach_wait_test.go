package main

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pull request still held by the server can take a message after its inbox is resubscribed on a
// reconnect. Hold the restart turn until after reconnect so a restart that reads without first
// detaching cannot escape detection by reading while the connection is down.
func TestARestartWhoseDetachWaitGivesUpReadsNoConsumerAndWaitsForTheConnection(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	link := testnats.StartProxy(t, url)
	t.Cleanup(link.Restore)
	rig := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, link.URL(), nil, nil)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	fake := clocktest.New(time.Unix(0, 0))
	relays.clock = fake
	// One turn, which the row can hold whole: a restart waiting for it waits in its select.
	relays.restarts = make(chan struct{}, 1)
	consumers := rig.deps.consumers.consumers
	// Every pull started after this reports when its Detach begins the drain of its inbox; the only
	// pull the row detaches is the one the run keeps.
	drained := make(chan struct{})
	var drainOnce sync.Once
	consumers.SetDrainObserver(func() { drainOnce.Do(func() { close(drained) }) })
	t.Cleanup(func() { consumers.SetDrainObserver(nil) })

	sessionID := "ses_relay_detach_wait_" + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	ctx := testwait.Context(t)
	run := &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
	_, kept, outcome := relays.restart(ctx, run)
	if kept == nil {
		t.Fatalf("the first restart of %s pulled nothing (outcome %d):\n%s", sessionID, outcome, rig.harness.logs.String())
	}
	t.Cleanup(kept.Stop)
	run.lost = kept

	// Whether a consumer read came, and whether the kept pull's drain had begun when the first did.
	var read, detachedAtRead atomic.Bool
	consumers.SetInfoFault(func(string) error {
		if !read.Swap(true) {
			select {
			case <-drained:
				detachedAtRead.Store(true)
			default:
			}
		}
		return nil
	})
	t.Cleanup(func() { consumers.SetInfoFault(nil) })

	link.Cut()
	if err := consumers.ForceReconnect(); err != nil {
		t.Fatalf("have nats.go reconnect the session-consumer connection: %v", err)
	}
	waitFor(t, "the kept pull's connection to be down while its proxy is cut", func() bool { return !kept.Connected() })
	relays.restarts <- struct{}{}

	type answer struct {
		pull    *bus.SessionPull
		outcome relayOutcome
	}
	answered := make(chan answer, 1)
	ids := make(chan uint64, 1)
	go func() {
		ids <- currentGoroutineID()
		_, pull, outcome := relays.restart(ctx, run)
		answered <- answer{pull, outcome}
	}()
	restart := testwait.Receive(t, "the restart's goroutine to start", ids)
	testwait.Until(t, "the restart to wait for its kept pull's connection", func() (string, bool) {
		state := restartStateOf(restart)
		return state.trace, state.inConnectionWait
	})
	fake.Advance(relayRestartCallBudget())

	type judged struct {
		state    restartState
		returned *answer
	}
	after := testwait.Until(t, "the restart to return or leave its wait once the relay's clock passed its call budget", func() (judged, bool) {
		select {
		case got := <-answered:
			return judged{returned: &got}, true
		default:
		}
		state := restartStateOf(restart)
		return judged{state: state}, state.parked && !state.underWaitConnected
	})
	link.Restore()
	waitFor(t, "the kept pull's connection to be back", kept.Connected)
	<-relays.restarts
	got := after.returned
	if got == nil {
		returned := testwait.Receive(t, "the restart that left its wait to return", answered)
		got = &returned
	}
	if got.pull != nil {
		got.pull.Stop()
	}
	if read.Load() && !detachedAtRead.Load() {
		t.Fatalf("the restart read the consumer with the pull it kept undetached, once its wait for that pull's connection gave up (outcome %d)", got.outcome)
	}
	if got.outcome != relayReconnected || !errors.Is(run.connLost, bus.ErrSessionPullReconnected) || run.connLostOnMain {
		t.Fatalf("the restart whose wait for its kept pull's connection gave up answered outcome %d with %v (main %t), want relayReconnected with the pull's loss, which the relay's loop waits for", got.outcome, run.connLost, run.connLostOnMain)
	}
	if read.Load() {
		t.Fatal("the restart whose wait gave up read the consumer")
	}

	// The relay's loop waits for the connection (relay), and the next restart detaches the pull
	// before it reads the consumer.
	if !bus.Reconnected(ctx, run.connLost) {
		t.Fatalf("the pull's loss %v named no connection that came back", run.connLost)
	}
	run.connLost = nil
	_, next, outcome := relays.restart(ctx, run)
	if next == nil {
		t.Fatalf("the restart once the connection was back pulled nothing (outcome %d):\n%s", outcome, rig.harness.logs.String())
	}
	next.Stop()
	if !read.Load() || !detachedAtRead.Load() {
		t.Fatalf("the restart once the connection was back read the consumer %t, after the kept pull's drain began %t; want both", read.Load(), detachedAtRead.Load())
	}
}

// currentGoroutineID is the id of the goroutine that calls it, as its trace's header gives it.
func currentGoroutineID() uint64 {
	var buf [64]byte
	header := strings.TrimPrefix(string(buf[:runtime.Stack(buf[:], false)]), "goroutine ")
	n, err := strconv.ParseUint(header[:strings.IndexByte(header, ' ')], 10, 64)
	if err != nil {
		panic(fmt.Sprintf("read the goroutine's id from %q: %v", header, err))
	}
	return n
}

// restartState is what a trace of a restart's goroutine shows.
type restartState struct {
	trace string
	// parked is a goroutine blocked, not running or runnable.
	parked bool
	// underWaitConnected is a goroutine inside bus.SessionPull.WaitConnected.
	underWaitConnected bool
	// inConnectionWait is one parked in that wait itself: the select of
	// bus.Client.ensureConnWithContext, which only the connection, a recheck or ctx's end wakes.
	inConnectionWait bool
}

// restartStateOf reads the trace of the goroutine id.
func restartStateOf(id uint64) restartState {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = runtime.Stack(buf, true)
	}
	prefix := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range strings.Split(string(buf[:n]), "\n\n") {
		if !strings.HasPrefix(trace, prefix) {
			continue
		}
		header, frames, _ := strings.Cut(trace, "\n")
		state := restartState{trace: trace}
		state.parked = !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable") && !strings.Contains(header, "[syscall")
		state.underWaitConnected = strings.Contains(frames, "bus.(*SessionPull).WaitConnected(")
		for _, line := range strings.Split(frames, "\n") {
			if strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "runtime.") {
				continue
			}
			state.inConnectionWait = state.parked && state.underWaitConnected && strings.HasPrefix(line, "github.com/sjawhar/envoy/internal/bus.(*Client).ensureConnWithContext(")
			break
		}
		return state
	}
	return restartState{trace: fmt.Sprintf("no goroutine %d", id)}
}
