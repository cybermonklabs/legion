package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Stop cancels and joins each source of asynchronous handovers before draining either client.
// Hold a real kept-copy forward until Stop reaches its join, then fail that forward: any retry
// pause runs on a clock the test never advances, so the handover needs its cancellation to end.
func TestTheListenersStopEndsTheRoleHandoversAndWaitsForThem(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"kept", "taken", "swept"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg := harness.config
			guards := newRoleKeepGuards()
			cfg.roleKeepDrains = guards
			cfg.clock = clocktest.New(time.Now())
			ctx := testwait.Context(t)
			awaiting := make(chan struct{})
			var began sync.Once
			guards.awaiting = func() { began.Do(func() { close(awaiting) }) }
			forwarding := make(chan struct{})
			proceed := make(chan struct{})
			var entered, released sync.Once
			release := func() { released.Do(func() { close(proceed) }) }
			const (
				role   = "kept-stop-wiring"
				holder = "ses_kept_stop_wiring"
			)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")
			if _, err := keepRoleMessage(cfg, role, item); err != nil {
				t.Fatalf("keep the role message; the listener log says why:\n%s", harness.logs.String())
			}
			claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
				entered.Do(func() { close(forwarding) })
				<-proceed
				return errors.New("the test failed the forward after the stop began joining")
			})
			sweepCtx, stopSweep := context.WithCancel(ctx)
			var stopped <-chan struct{}
			t.Cleanup(func() {
				stopSweep()
				guards.end()
				release()
				if !guards.running.wait(ctx) {
					t.Error("the handover did not return during cleanup")
				}
				if stopped != nil {
					testwait.Receive(t, "the stop to return during cleanup", stopped)
				}
			})
			switch source {
			case "kept":
				startHandover(cfg, role, runKeptRoleDrain)
			case "taken":
				startHandover(cfg, role, runTakenRoleDrain)
			case "swept":
				sweepKeptRoleLanes(sweepCtx, cfg, newKeptRoleSweep())
			}
			testwait.Receive(t, "the handover to forward the kept copy", forwarding)
			drainedWhileRunning := make(chan struct{}, 1)
			stopReturned := make(chan struct{})
			stopped = stopReturned
			go func() {
				defer close(stopReturned)
				stopListener(cfg.logger, listenerParts{
					server: &http.Server{},
					client: harness.client,
					lane: roleLane{forwards: newRoleForwarder(cfg), stopWatch: func() {
						if !guards.running.wait(endedContext()) {
							drainedWhileRunning <- struct{}{}
						}
					}},
					handovers: guards,
				}, listenerLoops{stop: stopSweep})
			}()

			select {
			case <-awaiting:
			case <-stopped:
				t.Fatalf("the stop returned before it began a wait for the handover, which still runs; log:\n%s", harness.logs.String())
			case <-ctx.Done():
				t.Fatalf("the stop neither waited for the handover nor returned by the test's deadline; log:\n%s", harness.logs.String())
			}
			select {
			case <-guards.handovers.Done():
			default:
				t.Fatal("the stop began joining without cancelling the handovers")
			}
			if guards.running.wait(endedContext()) {
				t.Fatal("the stop lost track of a handover whose forward is still held")
			}
			release()
			testwait.Receive(t, "the stop to return", stopped)
			select {
			case <-drainedWhileRunning:
				t.Fatal("the role lane drained before the handover returned")
			default:
			}
			if logs := harness.logs.String(); strings.Contains(logs, "role handovers still running at shutdown") {
				t.Fatalf("the stop gave up its wait for the handover, which never ended:\n%s", logs)
			}
			if !guards.await(endedContext()) {
				t.Fatal("the stop returned with handovers still running")
			}
		})
	}

	t.Run("finished work wins cancellation", func(t *testing.T) {
		t.Parallel()
		var work inflight
		work.Add()
		// Complete after wait reads the nonzero count, while it evaluates the cancellation
		// channel. Both channels are then ready before its select, regardless of scheduling.
		ctx := &handoverFinishesOnDone{Context: endedContext(), finish: work.Done}
		if !work.wait(ctx) {
			t.Fatal("a finished handover read as still running when cancellation was ready too")
		}
	})
}

// handoverFinishesOnDone forces completion and cancellation to be ready at a wait's select.
// Once also makes repeated reads of Done obey context.Context's stable-channel contract.
type handoverFinishesOnDone struct {
	context.Context
	finish func()
	once   sync.Once
}

func (c *handoverFinishesOnDone) Done() <-chan struct{} {
	c.once.Do(c.finish)
	return c.Context.Done()
}
