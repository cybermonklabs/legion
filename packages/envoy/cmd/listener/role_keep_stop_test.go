package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's stop (stopListener, every step of shutdownListener but its exit) ends the roles'
// handovers and waits for each to return before it drains the role lane and the main client
// (roleKeepGuards.end, await). A handover is under way with its forward held: the forward returns
// only once the row lets it go, and the row lets it go only once the stop has begun its wait for the
// handovers (roleKeepGuards.awaiting). The forward then fails, so the handover's next step is the
// pause a failed walk earns, which runs on the configuration's fake clock and so ends only with
// the handover's context. The row wants the stop to return after the handover has, with no
// handover left running and no warning that one was. Every wait is the test's own deadline
// (testwait); the stop's own wait is its budget, stopHTTPGrace.
//
// The negative controls are the stop with either step taken out of main.go. With the end taken
// out, the handover's pause never ends, and the stop's wait gives up at its 10 s budget with "role
// handovers still running at shutdown": the row fails at that line. With the wait taken out, the
// stop returns before any wait for the handover begins: the row fails at its first check.
func TestTheListenersStopEndsTheRoleHandoversAndWaitsForThem(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	guards := newRoleKeepGuards()
	t.Cleanup(guards.end)
	awaiting := make(chan struct{})
	var began sync.Once
	guards.awaiting = func() { began.Do(func() { close(awaiting) }) }
	cfg.roleKeepDrains = guards
	cfg.clock = clocktest.New(time.Now())
	const (
		role   = "kept-stop-wiring"
		holder = "ses_kept_stop_wiring"
	)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")
	if _, err := keepRoleMessage(cfg, role, item); err != nil {
		t.Fatalf("keep the role message; the listener log says why:\n%s", harness.logs.String())
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	forwarding := make(chan struct{})
	proceed := make(chan struct{})
	var entered, released sync.Once
	release := func() { released.Do(func() { close(proceed) }) }
	defer release()
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		entered.Do(func() { close(forwarding) })
		<-proceed
		return errors.New("the row failed the forward once the stop waited for the handover")
	})
	laneClient, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the role lane's client: %v", err)
	}
	t.Cleanup(laneClient.Close)

	startHandover(cfg, role, runKeptRoleDrain)
	testwait.Receive(t, "the handover to forward the kept copy", forwarding)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopListener(cfg.logger, listenerParts{
			server:    &http.Server{},
			client:    harness.client,
			lane:      roleLane{client: laneClient, forwards: newRoleForwarder(cfg), stopWatch: func() {}},
			handovers: guards,
		}, listenerLoops{})
	}()

	select {
	case <-awaiting:
	case <-stopped:
		t.Fatalf("the stop returned before it began a wait for the handover, which still runs; log:\n%s", harness.logs.String())
	case <-testwait.Context(t).Done():
		t.Fatalf("the stop neither waited for the handover nor returned by the test's deadline; log:\n%s", harness.logs.String())
	}
	release()
	testwait.Receive(t, "the stop to return", stopped)
	if logs := harness.logs.String(); strings.Contains(logs, "role handovers still running at shutdown") {
		t.Fatalf("the stop gave up its wait for the handover, which never ended:\n%s", logs)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if !guards.await(ended) {
		t.Fatal("the stop returned with handovers still running")
	}
}
