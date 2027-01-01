package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type silentHub struct {
	*passHub
	relay *testnats.StallRelay
	clk   *clocktest.Fake
	met   *metrics.Registry
	logs  *logtest.Buffer
	conn  *nats.Conn
	pass  *rolePass
}

func startPassOnASilentHub(t *testing.T, question bool, others ...string) *silentHub {
	t.Helper()
	h := &silentHub{passHub: startPassHub(t, passListener, passUngranted, passRoleService), clk: clocktest.New(time.Now()), met: metrics.New(), logs: &logtest.Buffer{}}
	h.relay = testnats.StartStallRelay(t, h.URL())
	environment := h.environment(t, passListener)
	client, err := bus.Connect(append([]string{h.relay.URL()}, others...), bustest.Answered(t, bus.WithEnvironment(environment))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	h.conn = client.Connection()
	h.goesSilent(t)
	started := make(chan *rolePass, 1)
	go func() {
		deps := &listenerDeps{client: client, delivery: &listenerDeliveryHandlerConfig{}, clock: h.clk}
		logger, requests := logging.NewWithWriter("test-machine", h.logs), newListenerRequests(h.met)
		if question {
			started <- startRoleQuestion(deps, environment, newRoleQuestionGauge(h.met), requests, logger)
		} else {
			started <- startRolePass(deps, environment, newRolePassGauge(h.met), requests, logger)
		}
	}()
	h.leavesAQuestionUnanswered(t)
	h.pass = testwait.Receive(t, "the listener's start, which waits for one question alone", started)
	t.Cleanup(func() {
		h.pass.drain()
		h.relay.Move()
		if !h.pass.await(testwait.Context(t)) {
			t.Error("the confirmation loop did not stop")
		}
	})
	return h
}

func (h *silentHub) goesSilent(t *testing.T) {
	t.Helper()
	h.relay.Freeze()
	ctx := testnats.Context(t)
	go func() { _ = h.conn.FlushWithContext(ctx) }()
	h.relay.AwaitParked(t)
}

func (h *silentHub) leavesAQuestionUnanswered(t *testing.T) {
	t.Helper()
	h.clk.AwaitArmedAt(t, "the listener's question to NATS", h.clk.Now().Add(bus.RequestTimeout))
	h.clk.Advance(bus.RequestTimeout)
	h.clk.AwaitArmedAt(t, "the pause before the next question", h.clk.Now().Add(rolePassConfirmPause))
}

func (h *silentHub) asksNoMore(t *testing.T, what string) {
	t.Helper()
	h.clk.Advance(rolePassConfirmPause)
	testwait.Eventually(t, what, func() bool {
		h.pass.running.mu.Lock()
		defer h.pass.running.mu.Unlock()
		return h.pass.running.n == 0
	})
}

func (h *silentHub) losesItsConfirmation(t *testing.T) {
	t.Helper()
	h.relay.Move()
	h.pass.settle(h.pass.subscribe)
	if !h.pass.stands.Load() {
		t.Fatal("the confirmed subscription is not shown")
	}
	h.asksNoMore(t, "the initial confirmation retry to finish after its answer")
	h.goesSilent(t)
	settled := make(chan struct{})
	go func() {
		h.pass.settle(h.pass.subscribe)
		close(settled)
	}()
	h.leavesAQuestionUnanswered(t)
	testwait.Receive(t, "the unanswered confirmation to return", settled)
	if h.pass.stands.Load() {
		t.Fatal("an unanswered confirmation still shows the subscription")
	}
	h.relay.Move()
}

func (h *silentHub) signsInAgain(t *testing.T) {
	t.Helper()
	client := h.pass.deps.client
	hooked := client.HookedConnectionEvents()
	if err := h.conn.ForceReconnect(); err != nil {
		t.Fatalf("sign the listener in again: %v", err)
	}
	testwait.Eventually(t, "the reconnect hooks of the listener's next sign-in to end", func() bool {
		stall, err := client.HookStall()
		return client.HookedConnectionEvents() > hooked && stall == 0 && err == nil
	})
}

func TestOneQuestionAtATimeAsksNATSForTheSubscriptionUntilTheListenerStops(t *testing.T) {
	t.Parallel()
	for _, question := range []bool{false, true} {
		t.Run(map[bool]string{false: "send", true: "read"}[question], func(t *testing.T) {
			hub := startPassOnASilentHub(t, question)
			reconnected := func() { hub.pass.settle(hub.pass.subscribe) }
			hub.relay.Move()
			reconnected()
			if !hub.pass.stands.Load() {
				t.Fatal("a late confirmation did not set the subscription gauge")
			}
			hub.goesSilent(t)
			asked := make(chan struct{})
			go func() {
				defer close(asked)
				reconnected()
			}()
			hub.clk.AwaitArmedAt(t, "the question after the second reconnect", hub.clk.Now().Add(bus.RequestTimeout))
			hub.clk.Advance(bus.RequestTimeout)
			testwait.Receive(t, "the second reconnect's question to end", asked)
			hub.pass.running.mu.Lock()
			loops := hub.pass.running.n
			hub.pass.running.mu.Unlock()
			if loops != 1 {
				t.Fatalf("%d loops ask NATS for the subscription, want one", loops)
			}
			hub.leavesAQuestionUnanswered(t)
			hub.pass.drain()
			hub.relay.Move()
			if !hub.pass.await(testwait.Context(t)) {
				t.Fatal("the loop goes on after the listener's stop")
			}
			if lines := logLines(hub.logs.String(), hub.pass.name); len(lines) != 3 {
				t.Fatalf("the listener logged %q, want one line for each answer transition", lines)
			}
		})
	}
}

func TestASubscriptionThatNATSConfirmsLateIsShownOnceItIs(t *testing.T) {
	t.Parallel()
	for _, question := range []bool{false, true} {
		t.Run(map[bool]string{false: "send", true: "read"}[question], func(t *testing.T) {
			hub := startPassOnASilentHub(t, question)
			hub.clk.Advance(rolePassConfirmPause)
			hub.leavesAQuestionUnanswered(t)
			hub.clk.Advance(rolePassConfirmPause)
			lines := logLines(hub.logs.String(), hub.pass.name)
			if hub.pass.stands.Load() || len(lines) != 1 || !strings.Contains(lines[0], "not confirmed") {
				t.Fatalf("an unanswered subscription stands %t and logged %q", hub.pass.stands.Load(), lines)
			}
			hub.relay.Move()
			testwait.Eventually(t, "the late confirmation to set the gauge and to be logged", func() bool {
				return hub.pass.stands.Load() && len(logLines(hub.logs.String(), hub.pass.name)) > 1
			})
			if lines := logLines(hub.logs.String(), hub.pass.name); len(lines) != 2 || !strings.Contains(lines[1], "subscribed") {
				t.Fatalf("the listener logged %q, want one late confirmation", lines)
			}
			service := hub.roleService(t)
			if question {
				if answer := askRoleQuestionBody(t, service.service, []byte(`{}`)); answer.Result != native.LeaseResultUnavailable {
					t.Fatalf("an invalid question answered %+v", answer)
				}
			} else if answer, err := service.ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusBadRequest {
				t.Fatalf("an invalid send answered %+v (%v)", answer, err)
			}
		})
	}
}

func TestAListenerTakesHandOversOnlyWhileItsServerAsksForACredential(t *testing.T) {
	t.Parallel()
	hub := startPassHub(t, passListener, passRoleService)
	_, open := testnats.Start(t)
	environment, logs, met := hub.environment(t, passListener), &logtest.Buffer{}, metrics.New()
	client, err := bus.Connect([]string{hub.URL(), open}, bustest.Answered(t, bus.WithEnvironment(environment), bus.WithPromptReconnect())...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	deps := &listenerDeps{client: client, delivery: &listenerDeliveryHandlerConfig{}}
	logger, requests := logging.NewWithWriter("test-machine", logs), newListenerRequests(met)
	send := startRolePass(deps, environment, newRolePassGauge(met), requests, logger)
	read := startRoleQuestion(deps, environment, newRoleQuestionGauge(met), requests, logger)
	t.Cleanup(func() {
		send.drain()
		read.drain()
		send.await(testwait.Context(t))
		read.await(testwait.Context(t))
	})
	shows := func(stands bool) {
		t.Helper()
		testwait.Eventually(t, "both gauges to reflect the server's credential requirement", func() bool {
			return send.stands.Load() == stands && read.stands.Load() == stands
		})
	}
	shows(true)
	hub.StopServer(t)
	shows(false)
	testwait.Eventually(t, "both hand-over subscriptions to say why they take nothing on the open server", func() bool {
		return len(logLines(logs.String(), send.name+" stopped")) > 0 && len(logLines(logs.String(), read.name+" stopped")) > 0
	})
	anybody := &passRig{service: testnats.Connect(t, open, nats.CustomInboxPrefix(natsgrant.RoleServiceInbox))}
	t.Cleanup(anybody.service.Close)
	if answer, err := anybody.ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusServiceUnavailable {
		t.Fatalf("a send on an open server answered %+v (%v), want 503", answer, err)
	}
	if answer := askRoleQuestionBody(t, anybody.service, []byte(`{}`)); answer.Result != native.LeaseResultUnavailable || answer.RetryAfterMs != uint64(roleQuestionLater.Milliseconds()) {
		t.Fatalf("a question on an open server answered %+v", answer)
	}
	if lines := logLines(logs.String(), "asks its clients for no credential"); len(lines) == 0 || !strings.Contains(lines[0], `"level":"ERROR"`) {
		t.Fatalf("no credential-guard error was logged: %s", logs.String())
	}
	hub.StartServer(t)
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	shows(true)
	if answer, err := hub.roleService(t).ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusBadRequest {
		t.Fatalf("the guarded server's send answered %+v (%v)", answer, err)
	}
	if answer := askRoleQuestionBody(t, hub.roleService(t).service, []byte(`{}`)); answer.RetryAfterMs != uint64(roleQuestionUnreadable.Milliseconds()) {
		t.Fatalf("the guarded server's invalid question answered %+v", answer)
	}
}
