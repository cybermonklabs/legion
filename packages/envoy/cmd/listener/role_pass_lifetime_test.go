package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	guardedHub = `authorization { user: "pass-test", password: "pass-test" }`
	openHub    = ""
)

type passLifetimeRig struct {
	*passRig
	server              *testnats.Server
	openURL, guardedURL string
}

func newPassLifetimeRig(t *testing.T, logs io.Writer, beforeStart func(*bus.Client)) *passLifetimeRig {
	t.Helper()
	server, address := testnats.StartConfig(t, guardedHub, []string{"-js"}, false)
	guardedURL := strings.Replace(address, "nats://", "nats://pass-test:pass-test@", 1)
	rig := &passLifetimeRig{passRig: &passRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: guardedURL})},
		server: server, openURL: address, guardedURL: guardedURL}
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	rig.token = rig.namedToken(passSender, "INFRA")
	rig.deps.delivery.logger = rig.harness.config.logger
	beforeStart(rig.deps.client)
	rig.pass = startRolePass(rig.deps, servicePresented(bus.ServiceTokenFileEnvVar), newRolePassGauge(rig.met), newListenerRequests(rig.met), logging.NewWithWriter("test-machine", logs))
	if rig.pass == nil {
		t.Fatal("a listener on a guarded hub takes no hand-over")
	}
	t.Cleanup(func() {
		rig.pass.drain()
		rig.pass.await(testwait.Context(t))
	})
	return rig
}

func (r *passLifetimeRig) reconnect(t *testing.T, hub string) {
	t.Helper()
	guarded := hub == guardedHub
	if err := r.server.Reload(t, hub); err != nil {
		t.Fatalf("reload the hub so that it asks for a credential %t: %v", guarded, err)
	}
	client := r.deps.client
	conn, hooked := client.Connection(), client.HookedConnectionEvents()
	before := conn.Stats().Reconnects
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the listener: %v", err)
	}
	testwait.Eventually(t, fmt.Sprintf("the listener to be connected again to a hub that asks for a credential %t", guarded), func() bool {
		stall, _ := client.HookStall()
		return conn.IsConnected() && conn.Stats().Reconnects > before && conn.AuthRequired() == guarded &&
			(stall > 0 || client.HookedConnectionEvents() > hooked)
	})
}

func (r *passLifetimeRig) hooksSettled(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the listener's reconnect hooks to end", func() bool {
		stall, err := r.deps.client.HookStall()
		return stall == 0 && err == nil
	})
}

func (r *passLifetimeRig) asRoleService(t *testing.T, url string) *passRig {
	t.Helper()
	conn := testnats.Connect(t, url, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
	t.Cleanup(conn.Close)
	return &passRig{service: conn}
}

func (r *passLifetimeRig) requireNothingStored(t *testing.T) {
	t.Helper()
	if copies := r.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("a hand-over that came over an open hub stored %+v, want nothing", copies)
	}
}

func (r *passLifetimeRig) requireRestored(t *testing.T) {
	t.Helper()
	service := r.asRoleService(t, r.guardedURL)
	for range 12 {
		item := passEnvelope(passRole, "agent", passSender, "restored-"+id.New(), "over the guarded hub again")
		service.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "a hand-over after the guarded recovery", http.StatusAccepted)
	}
	service.askRaw(t, []byte(`{}`)).require(t, "a hand-over of nothing after the guarded recovery", http.StatusBadRequest)
	item := passEnvelope(passRole, "agent", passSender, "ordinary-"+id.New(), "over the ordinary publish route")
	r.route(t, r.token, item, nil).require(t, "the ordinary publish route after the guarded recovery", http.StatusAccepted)
	if gauge, ready := subscribedGauge(r.met), readyOf(t, r.deps.client); gauge != passSubscribed || ready != passServing {
		t.Fatalf("after the guarded recovery the listener shows %q and answers /readyz with %+v, want %q and %+v", gauge, ready, passSubscribed, passServing)
	}
	r.pass.drain()
	if !r.pass.await(testwait.Context(t)) {
		t.Fatal("the stop did not end the subscription that the recovery made")
	}
	if answer, err := service.ask(testwait.Context(t), []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a hand-over after the stop was answered %+v (%v), want no listener to take it", answer, err)
	}
}

type passHookGate struct {
	entered, opened chan struct{}
	open            func()
}

func newPassHookGate() *passHookGate {
	gate := &passHookGate{entered: make(chan struct{}, 1), opened: make(chan struct{})}
	gate.open = sync.OnceFunc(func() { close(gate.opened) })
	return gate
}

func (g *passHookGate) hold(client *bus.Client) {
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		select {
		case g.entered <- struct{}{}:
		default:
		}
		<-g.opened
		return nil
	})
}

const passLatchReply = "pass-callback-latch"

type passCallbackLatch struct {
	entered, opened chan struct{}
	open            func()
}

func newPassCallbackLatch() *passCallbackLatch {
	latch := &passCallbackLatch{entered: make(chan struct{}, 1), opened: make(chan struct{})}
	latch.open = sync.OnceFunc(func() { close(latch.opened) })
	return latch
}

func (l *passCallbackLatch) Write(line []byte) (int, error) {
	if bytes.Contains(line, []byte(passLatchReply)) {
		l.entered <- struct{}{}
		<-l.opened
	}
	return len(line), nil
}

func TestAHandOverOverAnOpenHubStoresNothingAndAGuardedHubTakesThemAgain(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	rig := newPassLifetimeRig(t, logs, func(*bus.Client) {})
	rig.reconnect(t, openHub)
	rig.hooksSettled(t)

	forged := passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "open-"+id.New(), "from anybody"))
	rig.asRoleService(t, rig.openURL).send(t, forged).require(t, "a hand-over over the open hub", http.StatusServiceUnavailable)
	rig.requireNothingStored(t)
	if gauge, ready := subscribedGauge(rig.met), readyOf(t, rig.deps.client); gauge != passNotSubscribed || ready != passServing {
		t.Fatalf("on the open hub the listener shows %q and answers /readyz with %+v, want %q and %+v", gauge, ready, passNotSubscribed, passServing)
	}
	if lines := logLines(logs.String(), "role pass stopped"); len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) || !strings.Contains(lines[0], "asks its clients for no credential") {
		t.Fatalf("the listener logged %q, want one error that says why it takes no hand-over", lines)
	}

	rig.reconnect(t, guardedHub)
	rig.hooksSettled(t)
	rig.requireRestored(t)
}

func TestAHandOverQueuedOnAnOpenHubIsNotServedAfterTheGuardedRecovery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		hooksFirst bool
	}{{"its callback runs before the reconnect hooks", false}, {"its callback runs after the reconnect hooks", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gate, latch := newPassHookGate(), newPassCallbackLatch()
			rig := newPassLifetimeRig(t, latch, gate.hold)
			t.Cleanup(gate.open)
			t.Cleanup(latch.open)
			conn, sub, closed := rig.deps.client.Connection(), rig.pass.sub, rig.pass.closed
			if err := conn.PublishRequest(native.RolePassSubject, passLatchReply, []byte(`{}`)); err != nil {
				t.Fatalf("send the message that holds the callback: %v", err)
			}
			testwait.Receive(t, "the hand-over callback to be held", latch.entered)

			rig.reconnect(t, openHub)
			testwait.Receive(t, "the reconnect hooks to be held before the hand-overs' own", gate.entered)
			forged := passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "queued-"+id.New(), "from anybody"))
			anybody := rig.asRoleService(t, rig.openURL).service
			if err := anybody.PublishRequest(native.RolePassSubject, natsgrant.RoleServiceInbox+".forged", encodedPass(t, forged)); err != nil {
				t.Fatalf("hand over on the open hub: %v", err)
			}
			if err := anybody.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush the hand-over on the open hub: %v", err)
			}
			testwait.Eventually(t, "the held subscription to have received the hand-over", func() bool {
				pending, _, err := sub.Pending()
				return err == nil && pending == 2
			})
			if !conn.IsConnected() || conn.AuthRequired() {
				t.Fatal("the hand-over was not received on the open hub; the test proves nothing")
			}

			rig.reconnect(t, guardedHub)
			if row.hooksFirst {
				gate.open()
				rig.hooksSettled(t)
			}
			ended := make(chan struct{})
			if err := conn.Barrier(func() { close(ended) }); err != nil {
				t.Fatalf("mark the end of the queued callbacks: %v", err)
			}
			latch.open()
			testwait.Receive(t, "every queued callback to end", ended)
			if !sub.IsValid() {
				testwait.Receive(t, "the retired subscription's last callback to end", closed)
			}
			if !rig.pass.running.wait(testwait.Context(t)) {
				t.Fatal("a hand-over still runs")
			}
			rig.requireNothingStored(t)

			gate.open()
			rig.hooksSettled(t)
			rig.requireRestored(t)
		})
	}
}

func TestAStopDuringAReconnectLeavesNoSubscriptionForHandOvers(t *testing.T) {
	t.Parallel()
	gate := newPassHookGate()
	rig := newPassLifetimeRig(t, io.Discard, gate.hold)
	t.Cleanup(gate.open)
	rig.reconnect(t, guardedHub)
	testwait.Receive(t, "the reconnect hooks to be held before the hand-overs' own", gate.entered)
	rig.pass.drain()
	gate.open()
	rig.hooksSettled(t)
	if !rig.pass.await(testwait.Context(t)) {
		t.Fatal("the stop did not end the subscription")
	}
	if answer, err := rig.asRoleService(t, rig.guardedURL).ask(testwait.Context(t), []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a hand-over after the stop was answered %+v (%v), want no listener to take it", answer, err)
	}
}

func TestAnUnconfirmedHandOverSubscriptionClearsItsGaugeUntilTheRetryAnswers(t *testing.T) {
	t.Parallel()
	hub := startPassOnASilentHub(t)
	hub.relay.Move()
	hub.pass.settle(hub.pass.subscribe)
	if gauge := subscribedGauge(hub.met); gauge != passSubscribed {
		t.Fatalf("the confirmed subscription shows %q, want %q", gauge, passSubscribed)
	}
	hub.clk.Advance(rolePassConfirmPause)
	testwait.Eventually(t, "the initial confirmation retry to finish after its answer", func() bool {
		hub.pass.running.mu.Lock()
		defer hub.pass.running.mu.Unlock()
		return hub.pass.running.n == 0
	})
	hub.goesSilent(t)
	settled := make(chan struct{})
	go func() {
		hub.pass.settle(hub.pass.subscribe)
		close(settled)
	}()
	hub.leavesAQuestionUnanswered(t)
	testwait.Receive(t, "the unanswered confirmation to return", settled)
	if gauge := subscribedGauge(hub.met); gauge != passNotSubscribed {
		t.Fatalf("an unanswered confirmation still shows %q, want %q", gauge, passNotSubscribed)
	}
	hub.relay.Move()
	hub.clk.Advance(rolePassConfirmPause)
	testwait.Eventually(t, "the existing confirmation retry to restore the subscription gauge", func() bool {
		return subscribedGauge(hub.met) == passSubscribed
	})
	if answer, err := hub.roleService(t).ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusBadRequest {
		t.Fatalf("the recovered subscription answered %+v (%v), want 400 for the malformed hand-over", answer, err)
	}
	hub.pass.drain()
	if !hub.pass.await(testwait.Context(t)) {
		t.Fatal("the listener's stop left a confirmation retry running")
	}
}
