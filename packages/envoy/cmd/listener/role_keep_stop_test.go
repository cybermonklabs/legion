package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's stop closes handover admission, cancels the admitted handovers and joins them
// before it drains either client, for each source of asynchronous handovers.
//
// Each source hands a role's lane of two kept copies to the role's live holder through the
// listener's own forward (startRoleForward), on a connection that runs through a proxy. The proxy
// holds each copy's forward on its way to the server until the test releases it. The first forward
// is held while the stop begins: the stop must cancel the handover, reach its join, and neither
// return nor drain the role lane while that handover runs. The first forward is then released. The
// cancelled handover cannot confirm its cursor write, so its walk ends at the first copy, forwarded
// and unconfirmed, and never forwards the second. A handover that nothing cancelled goes on to the
// second copy and waits at the proxy again, which the control shows.
func TestTheListenersStopEndsTheRoleHandoversAndWaitsForThem(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"kept", "taken", "swept"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			// The ordering probe's capture is the taken row's acknowledgement clock alone.
			var capture *claimContextCapture
			var options []bus.ConnectOption
			if source == "taken" {
				capture = &claimContextCapture{Fake: clocktest.New(time.Now())}
				options = append(options, bus.WithPublishAcknowledgementClock(capture))
			}
			h := newHeldKeptCopies(t, "kept-stop-"+source, "ses_kept_stop_"+source, options...)
			awaiting := make(chan struct{})
			var began sync.Once
			h.guards.awaiting = func() { began.Do(func() { close(awaiting) }) }
			sweepCtx, stopSweep := context.WithCancel(h.ctx)
			var stopped <-chan struct{}
			t.Cleanup(func() {
				stopSweep()
				h.finish(t)
				if stopped != nil {
					testwait.Receive(t, "the stop to return during cleanup", stopped)
				}
			})
			if capture != nil {
				capture.arm()
			}
			switch source {
			case "kept":
				startHandover(h.cfg, h.role, runKeptRoleDrain)
			case "taken":
				startHandover(h.cfg, h.role, runTakenRoleDrain)
			case "swept":
				sweepKeptRoleLanes(sweepCtx, h.cfg, newKeptRoleSweep())
			}
			testwait.Receive(t, "the handover's forward of the first kept copy to be held at the proxy", h.withheldFirst.Held())
			drainedWhileRunning := make(chan struct{}, 1)
			stopReturned := make(chan struct{})
			stopped = stopReturned
			go func() {
				defer close(stopReturned)
				stopListener(h.cfg.logger, listenerParts{
					server: &http.Server{},
					client: h.harness.client,
					lane: roleLane{forwards: newRoleForwarder(h.cfg), stopWatch: func() {
						if !h.guards.running.wait(endedContext()) {
							drainedWhileRunning <- struct{}{}
						}
					}},
					handovers: h.guards,
				}, listenerLoops{stop: stopSweep})
			}()

			select {
			case <-awaiting:
			case <-stopped:
				t.Fatalf("the stop returned before it began a wait for the handover, which still runs; log:\n%s", h.harness.logs.String())
			case <-h.ctx.Done():
				t.Fatalf("the stop neither waited for the handover nor returned by the test's deadline; log:\n%s", h.harness.logs.String())
			}
			select {
			case <-h.guards.handovers.Done():
			default:
				t.Fatal("the stop began joining without cancelling the handovers")
			}
			if h.guards.running.wait(endedContext()) {
				t.Fatal("the stop lost track of a handover whose forward is still held")
			}
			select {
			case <-stopped:
				t.Fatal("the stop returned while a handover's forward was still held at the proxy")
			default:
			}
			select {
			case <-h.withheldSecond.Held():
				t.Fatal("the handover forwarded the second kept copy while the first copy's forward was still held")
			default:
			}

			if capture != nil {
				// The probe: the stored cursor is the walk's claim of the first copy, exactly one
				// claim context was captured, and that context has ended with the stop's cancel
				// before the held forward is released. Nothing here cancels it or moves a clock.
				claimed, err := h.observer.ReadKeptRoleCursor(h.ctx, h.role)
				if err != nil {
					t.Fatalf("read role %s's kept-lane cursor: %v", h.role, err)
				}
				if claimed.Cursor.Kept != 0 || claimed.Cursor.Claiming != h.keptFirst.sequence {
					t.Fatalf("role %s's cursor is %+v while the first forward is held, want the walk's claim of the first copy at %d", h.role, claimed.Cursor, h.keptFirst.sequence)
				}
				walk := capture.claim(t)
				testwait.Receive(t, "the walk's own context to end with the stop's cancel", walk.Done())
				if err := walk.Err(); !errors.Is(err, context.Canceled) {
					t.Fatalf("the walk's context ended with %v, want context.Canceled", err)
				}
			}
			h.withheldFirst.Release()
			select {
			case <-stopped:
			case <-h.withheldSecond.Held():
				t.Fatalf("the handover the stop cancelled went on to forward the second kept copy; log:\n%s", h.harness.logs.String())
			case <-h.ctx.Done():
				t.Fatalf("the stop did not return by the test's deadline after the first forward was released; log:\n%s", h.harness.logs.String())
			}
			select {
			case <-drainedWhileRunning:
				t.Fatal("the role lane drained before the handover returned")
			default:
			}
			if logs := h.harness.logs.String(); strings.Contains(logs, "role handovers still running at shutdown") {
				t.Fatalf("the stop gave up its wait for the handover, which never ended:\n%s", logs)
			}
			if !h.guards.await(endedContext()) {
				t.Fatal("the stop returned with handovers still running")
			}
			select {
			case <-h.withheldSecond.Held():
				t.Fatal("the second kept copy's forward reached the proxy after the stop returned")
			default:
			}
			h.requireFirstForwardUnconfirmed(t)
		})
	}

	// The control: the same lane, forward and proxy, and a handover nothing cancels. Its walk
	// confirms the first copy and forwards the second, which the proxy holds, so the second
	// forward's hold is what shows the cancelled handovers above did not go on.
	t.Run("control: a handover nothing cancelled forwards the second copy too", func(t *testing.T) {
		t.Parallel()
		h := newHeldKeptCopies(t, "kept-stop-control", "ses_kept_stop_control")
		startHandover(h.cfg, h.role, runKeptRoleDrain)
		testwait.Receive(t, "the handover's forward of the first kept copy to be held at the proxy", h.withheldFirst.Held())
		h.withheldFirst.Release()
		testwait.Receive(t, "the uncancelled handover's forward of the second kept copy to be held at the proxy", h.withheldSecond.Held())
	})

	// A stop closes admission under the lock the join's count is kept under: a handover admitted
	// before it is counted, one after it is refused, and a refused start gives back what it took.
	t.Run("a stopped set admits no handover and gives back what a refused start took", func(t *testing.T) {
		t.Parallel()
		harness := newListenerDeliveryHarness(t)
		cfg := harness.config
		guards := newRoleKeepGuards()
		cfg.roleKeepDrains = guards
		ctx := testwait.Context(t)
		const (
			role   = "kept-stop-admission"
			holder = "ses_kept_stop_admission"
		)
		agentSubject := contracts.LegacyAgentSubject(holder)
		if _, err := keepRoleMessage(cfg, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-first"), bus.Keep{}); err != nil {
			t.Fatalf("keep the first role message; the listener log says why:\n%s", harness.logs.String())
		}
		claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})

		// The control for the sweep below: while admission is open, a pass hands the lane over
		// and the handover stores its forward, so the pass that meets the stopped set reaches the
		// same start.
		open := newKeptRoleSweep()
		sweepKeptRoleLanes(ctx, cfg, open)
		testwait.Until(t, "the open sweep's handover to store its forward of the first copy on the holder's agent subject", func() (struct{}, bool) {
			_, err := harness.client.LastStoredMessage(ctx, agentSubject)
			return struct{}{}, err == nil
		})
		testwait.Eventually(t, "the open sweep's handover to give back its guard and its slot", func() bool {
			return len(open.slots) == 0 && guards.idle(role)
		})

		// A handover admitted before the stop is counted, so the join waits for it.
		admitted := newBlockedHandover(t)
		if !guards.run(admitted.run) {
			t.Fatal("a handover was refused before the stop began")
		}
		guards.end()
		if guards.await(endedContext()) {
			t.Fatal("the join read no handover running, though one admitted before the stop has not returned")
		}
		admitted.release()
		if !guards.await(ctx) {
			t.Fatal("the join did not end once the admitted handover returned")
		}

		// After the stop nothing is admitted, and a start that is refused leaves no count of
		// started handovers and no guard held.
		refused := newBlockedHandover(t)
		if guards.run(refused.run) {
			t.Fatal("a handover was admitted after the stop closed admission")
		}
		startHandover(cfg, role, refused.drain)
		if refused.ran.Load() || !guards.running.wait(endedContext()) {
			t.Fatal("startHandover ran a handover after the stop closed admission")
		}
		if !guards.idle(role) {
			t.Fatalf("a start the stop refused left role %s's count of started handovers or its guard held", role)
		}

		// A sweep pass over a lane with a copy left meets the stopped set: it gives back the
		// role's guard and its slot, and ends.
		if _, err := keepRoleMessage(cfg, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-second"), bus.Keep{}); err != nil {
			t.Fatalf("keep the second role message; the listener log says why:\n%s", harness.logs.String())
		}
		closed := newKeptRoleSweep()
		sweepKeptRoleLanes(ctx, cfg, closed)
		if held := len(closed.slots); held != 0 {
			t.Fatalf("the sweep pass that met the stopped set kept %d slots of its pool", held)
		}
		if !guards.idle(role) {
			t.Fatalf("the sweep pass that met the stopped set kept role %s's guard", role)
		}
		if !guards.running.wait(endedContext()) {
			t.Fatal("the sweep pass that met the stopped set started a handover")
		}
	})

	t.Run("finished work wins cancellation", func(t *testing.T) {
		t.Parallel()
		for attempt := range 1000 {
			var work inflight
			work.Add()
			// Complete after wait reads the nonzero count, while it evaluates the cancellation
			// channel. Both channels are then ready before its select, regardless of scheduling.
			ctx := &handoverFinishesOnDone{Context: endedContext(), finish: work.Done}
			if !work.wait(ctx) {
				t.Fatalf("attempt %d: a finished handover read as still running when cancellation was ready too", attempt)
			}
		}
	})
}

// heldKeptCopies is a role's kept lane with two copies, a live holder, and a listener whose
// connection runs through a proxy that holds back each copy's forward to the holder's agent
// subject (testnats.Proxy.Withhold) until the test releases it. The forward is the listener's own
// (startRoleForward); its window and the handover's pauses run on a clock nothing moves, so a
// loaded machine cannot end the window of a forward the proxy holds. The handover's own windows
// are the context package's contexts, armed at the test's give-up (clocktest.TimeoutsAtGiveUp), as
// the real clock's are: the stop's cancel of the handovers then ends the walk's context, which the
// walk derives from the handover's window with context.WithTimeout, before the stop's cancel
// returns. A window on the fake would pass that cancel on from a goroutine of its own
// (clock.WithShownDeadline's doc says why), so a released forward could confirm its cursor write
// before the walk saw the stop.
type heldKeptCopies struct {
	harness      listenerDeliveryHarness
	cfg          listenerDeliveryHandlerConfig
	guards       *roleKeepGuards
	ctx          context.Context
	role, holder string
	agentSubject string
	// observer reads the stream directly, past the proxy and the listener's own client.
	observer       *bus.Client
	first, second  contracts.Envelope
	keptFirst      keptRoleCopy
	withheldFirst  *testnats.Withheld
	withheldSecond *testnats.Withheld
}

func newHeldKeptCopies(t *testing.T, role, holder string, options ...bus.ConnectOption) *heldKeptCopies {
	t.Helper()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	harness := newListenerDeliveryHarnessWith(t, setupPublishTestClientOn(t, proxy.URL(), options...), nil)
	h := &heldKeptCopies{
		harness:      harness,
		cfg:          harness.config,
		guards:       newRoleKeepGuards(),
		ctx:          testwait.Context(t),
		role:         role,
		holder:       holder,
		agentSubject: contracts.LegacyAgentSubject(holder),
		observer:     setupPublishTestClientOn(t, url),
	}
	h.cfg.roleKeepDrains = h.guards
	clk := clocktest.New(time.Now())
	h.cfg.clock = clocktest.TimeoutsAtGiveUp(t, clk)
	h.cfg.forwardRole = startRoleForward(h.cfg.client, clk)
	h.first = listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-first")
	h.second = listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-second")
	var err error
	if h.keptFirst, err = keepRoleMessage(h.cfg, role, h.first, bus.Keep{}); err != nil {
		t.Fatalf("keep the first role message: %v; the listener log says why:\n%s", err, harness.logs.String())
	}
	if _, err = keepRoleMessage(h.cfg, role, h.second, bus.Keep{}); err != nil {
		t.Fatalf("keep the second role message: %v; the listener log says why:\n%s", err, harness.logs.String())
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	h.withheldFirst = proxy.Withhold(h.agentSubject, h.first.DedupeKey)
	h.withheldSecond = proxy.Withhold(h.agentSubject, h.second.DedupeKey)
	t.Cleanup(func() { h.finish(t) })
	return h
}

// finish ends the handovers and releases both held forwards, so no handover is left waiting on a
// forward the proxy still holds, and waits for the handovers to return. It may run more than once.
func (h *heldKeptCopies) finish(t *testing.T) {
	t.Helper()
	h.guards.end()
	h.withheldFirst.Release()
	h.withheldSecond.Release()
	if !h.guards.running.wait(h.ctx) {
		t.Error("a handover did not return once the handovers were ended and both held forwards were released")
	}
}

// requireFirstForwardUnconfirmed requires the outcome of a handover cancelled while the first
// copy's forward was held: the forward was stored once the proxy released it, but the cancelled
// walk could not confirm its cursor write, so the stream's cursor still holds the claim of the
// first copy and the second copy was never claimed or forwarded. The handover reports that
// uncertain outcome as the one failed drain it is.
func (h *heldKeptCopies) requireFirstForwardUnconfirmed(t *testing.T) {
	t.Helper()
	failed := linesIn(h.harness.logs.String(), "listener kept role drain failed", map[string]any{"role": h.role})
	if len(failed) != 1 {
		t.Fatalf("the cancelled handover reported %d failed drains of role %s, want one:\n%s", len(failed), h.role, h.harness.logs.String())
	}
	assertRecordFields(t, failed[0], map[string]any{"level": "ERROR"})
	assertRecordErrorCarries(t, failed[0], fmt.Sprintf("kept-lane cursor to kept %d claiming 0", h.keptFirst.sequence))
	assertRecordErrorCarries(t, failed[0], context.Canceled.Error())

	forwarded, err := h.observer.LastStoredMessage(h.ctx, h.agentSubject)
	if err != nil {
		t.Fatalf("read the holder's agent subject: %v", err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(forwarded.Data, &item); err != nil {
		t.Fatalf("decode the newest message on the holder's agent subject: %v", err)
	}
	if want := contracts.RoleForwardDedupeKey(h.first, h.holder); item.DedupeKey != want {
		t.Fatalf("the newest message on the holder's agent subject carries dedupe key %q, want the first copy's forward %q", item.DedupeKey, want)
	}
	cursor, err := h.observer.ReadKeptRoleCursor(h.ctx, h.role)
	if err != nil {
		t.Fatalf("read role %s's kept-lane cursor: %v", h.role, err)
	}
	if cursor.Cursor.Kept != 0 || cursor.Cursor.Claiming != h.keptFirst.sequence {
		t.Fatalf("role %s's cursor is %+v, want the claim of the first copy at %d, which the cancelled walk could not confirm", h.role, cursor.Cursor, h.keptFirst.sequence)
	}
}

// blockedHandover is a handover's body that records that it started and runs until release, so a
// handover the stop wrongly admitted is still counted when the test reads the count.
type blockedHandover struct {
	ran  atomic.Bool
	open chan struct{}
	once sync.Once
}

// newBlockedHandover makes a blocked handover that the test's end releases.
func newBlockedHandover(t *testing.T) *blockedHandover {
	t.Helper()
	b := &blockedHandover{open: make(chan struct{})}
	t.Cleanup(b.release)
	return b
}

// run is the body roleKeepGuards.run starts.
func (b *blockedHandover) run(context.Context) {
	b.ran.Store(true)
	<-b.open
}

// drain is the body startHandover starts.
func (b *blockedHandover) drain(ctx context.Context, _ listenerDeliveryHandlerConfig, _ string) {
	b.run(ctx)
}

func (b *blockedHandover) release() { b.once.Do(func() { close(b.open) }) }

// handoverFinishesOnDone forces completion and cancellation to be ready at a wait's select.
// Once runs finish on the first read of Done only: a second inflight.Done would panic.
type handoverFinishesOnDone struct {
	context.Context
	finish func()
	once   sync.Once
}

func (c *handoverFinishesOnDone) Done() <-chan struct{} {
	c.once.Do(c.finish)
	return c.Context.Done()
}

// claimContextCapture is the ordering probe's acknowledgement clock for the listener's client: a
// fresh clocktest.Fake, as heldClient gives every client, whose WithTimeout, once armed, also
// keeps the parent context of each publish that the walk's write of its claim makes. That write is
// walkKeptRole's direct call of roleKeepLaneCursor.write; the walk's confirm and end write through
// functions of their own, and a takeover pass's publishes come through neither. Every bound is the
// Fake's own.
type claimContextCapture struct {
	*clocktest.Fake
	armed  atomic.Bool
	mu     sync.Mutex
	claims []context.Context
}

func (c *claimContextCapture) arm() { c.armed.Store(true) }

func (c *claimContextCapture) WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if c.armed.Load() && claimWriteCaller() {
		c.mu.Lock()
		c.claims = append(c.claims, parent)
		c.mu.Unlock()
	}
	return c.Fake.WithTimeout(parent, d)
}

// claim is the one claim context the capture kept, and fails t unless it kept exactly one.
func (c *claimContextCapture) claim(t *testing.T) context.Context {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.claims) != 1 {
		t.Fatalf("the probe captured %d contexts of the walk's claim write, want exactly 1", len(c.claims))
	}
	return c.claims[0]
}

// claimWriteCaller reports whether the publish its caller bounds was made by
// roleKeepLaneCursor.write called directly from walkKeptRole. Under go test, package main's
// functions carry the package's import path, not "main".
func claimWriteCaller() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	previous := ""
	for {
		frame, more := frames.Next()
		if previous == "github.com/sjawhar/envoy/cmd/listener.(*roleKeepLaneCursor).write" && frame.Function == "github.com/sjawhar/envoy/cmd/listener.walkKeptRole" {
			return true
		}
		previous = frame.Function
		if !more {
			return false
		}
	}
}
