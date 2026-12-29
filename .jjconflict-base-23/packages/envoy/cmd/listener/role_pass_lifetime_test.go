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

func onEachHandOver(t *testing.T, test func(t *testing.T, question bool)) {
	t.Helper()
	for _, question := range []bool{false, true} {
		t.Run(map[bool]string{false: "send", true: "read"}[question], func(t *testing.T) {
			t.Parallel()
			test(t, question)
		})
	}
}

type passLifetimeRig struct {
	*passRig
	question            bool
	server              *testnats.Server
	openURL, guardedURL string
}

func newPassLifetimeRig(t *testing.T, question bool, logs io.Writer, beforeStart func(*bus.Client)) *passLifetimeRig {
	t.Helper()
	server, address := testnats.StartConfig(t, guardedHub, []string{"-js"}, false)
	guardedURL := strings.Replace(address, "nats://", "nats://pass-test:pass-test@", 1)
	rig := &passLifetimeRig{passRig: &passRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: guardedURL})},
		question: question, server: server, openURL: address, guardedURL: guardedURL}
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	rig.token = rig.namedToken(passSender, "INFRA")
	rig.deps.delivery.logger = rig.harness.config.logger
	beforeStart(rig.deps.client)
	environment, requests := servicePresented(bus.ServiceTokenFileEnvVar), newListenerRequests(rig.met)
	logger := logging.NewWithWriter("test-machine", logs)
	if question {
		rig.pass = startRoleQuestion(rig.deps, environment, newRoleQuestionGauge(rig.met), requests, logger)
	} else {
		rig.pass = startRolePass(rig.deps, environment, newRolePassGauge(rig.met), requests, logger)
	}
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

func (r *passLifetimeRig) handOver(t *testing.T, words string) []byte {
	t.Helper()
	if !r.question {
		return encodedPass(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "lifetime-"+id.New(), words)))
	}
	body, err := native.EncodeRolePassRead(native.RolePassRead{Role: passRole, Project: "INFRA", Caller: passDispatch()})
	if err != nil {
		t.Fatalf("encode the question: %v", err)
	}
	return body
}

func (r *passLifetimeRig) requireServed(t *testing.T, service *passRig, what string) {
	t.Helper()
	body := r.handOver(t, what)
	if !r.question {
		service.askRaw(t, body).require(t, what, http.StatusAccepted)
		return
	}
	if answer := askRoleQuestionBody(t, service.service, body); answer.Result != native.LeaseResultNoLease {
		t.Fatalf("%s answered %+v, want that nobody holds the role", what, answer)
	}
}

func (r *passLifetimeRig) requireTurnedAway(t *testing.T, service *passRig, what string) {
	t.Helper()
	body := r.handOver(t, what)
	if !r.question {
		service.askRaw(t, body).require(t, what, http.StatusServiceUnavailable)
		return
	}
	if answer := askRoleQuestionBody(t, service.service, body); answer.Result != native.LeaseResultUnavailable || answer.RetryAfterMs != uint64(roleQuestionLater.Milliseconds()) {
		t.Fatalf("%s answered %+v, want unavailable and a retry after %s", what, answer, roleQuestionLater)
	}
}

func requireMalformedRefused(t *testing.T, service *passRig, question bool, what string) {
	t.Helper()
	if !question {
		service.askRaw(t, []byte(`{}`)).require(t, what, http.StatusBadRequest)
		return
	}
	if answer := askRoleQuestionBody(t, service.service, []byte(`{}`)); answer.Result != native.LeaseResultUnavailable || answer.RetryAfterMs != uint64(roleQuestionUnreadable.Milliseconds()) {
		t.Fatalf("%s answered %+v, want unavailable and a retry after %s", what, answer, roleQuestionUnreadable)
	}
}

func (r *passLifetimeRig) requireNothingServed(t *testing.T, what string) {
	t.Helper()
	if copies := r.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("%s stored %+v, want nothing", what, copies)
	}
	series := fmt.Sprintf(`envoy_listener_requests_total{credential=%q,path=%q}`, credentialRolePass, r.pass.subject)
	if served := counterValue(t, string(r.met.Text("envoy_listener_requests_total")), series); served > 0 {
		t.Fatalf("%s was served %d times, want none", what, served)
	}
}

func (r *passLifetimeRig) requireNoneTaken(t *testing.T) {
	t.Helper()
	service := r.asRoleService(t, r.guardedURL).service
	if _, err := service.RequestWithContext(testwait.Context(t), r.pass.subject, []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a hand-over after the stop ended with %v, want no listener to take it", err)
	}
}

func (r *passLifetimeRig) requireRestored(t *testing.T) {
	t.Helper()
	service := r.asRoleService(t, r.guardedURL)
	for range 12 {
		r.requireServed(t, service, "a hand-over after the guarded recovery")
	}
	requireMalformedRefused(t, service, r.question, "a hand-over of nothing after the guarded recovery")
	item := passEnvelope(passRole, "agent", passSender, "ordinary-"+id.New(), "over the ordinary publish route")
	r.route(t, r.token, item, nil).require(t, "the ordinary publish route after the guarded recovery", http.StatusAccepted)
	if stands, ready := r.pass.stands.Load(), readyOf(t, r.deps.client); !stands || ready != passServing {
		t.Fatalf("after the guarded recovery the subscription stands %t and /readyz answers %+v, want true and %+v", stands, ready, passServing)
	}
	r.pass.drain()
	if !r.pass.await(testwait.Context(t)) {
		t.Fatal("the stop did not end the subscription that the recovery made")
	}
	r.requireNoneTaken(t)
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
	onEachHandOver(t, func(t *testing.T, question bool) {
		logs := &logtest.Buffer{}
		rig := newPassLifetimeRig(t, question, logs, func(*bus.Client) {})
		rig.reconnect(t, openHub)
		rig.hooksSettled(t)

		rig.requireTurnedAway(t, rig.asRoleService(t, rig.openURL), "a hand-over over the open hub")
		rig.requireNothingServed(t, "a hand-over that came over an open hub")
		if stands, ready := rig.pass.stands.Load(), readyOf(t, rig.deps.client); stands || ready != passServing {
			t.Fatalf("on the open hub the subscription stands %t and /readyz answers %+v, want false and %+v", stands, ready, passServing)
		}
		if lines := logLines(logs.String(), rig.pass.name+" stopped"); len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) || !strings.Contains(lines[0], "asks its clients for no credential") {
			t.Fatalf("the listener logged %q, want one error that says why it takes no hand-over", lines)
		}

		rig.reconnect(t, guardedHub)
		rig.hooksSettled(t)
		rig.requireRestored(t)
	})
}

func TestAHandOverQueuedOnAnOpenHubIsNotServedAfterTheGuardedRecovery(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		for _, row := range []struct {
			name       string
			hooksFirst bool
		}{{"its callback runs before the reconnect hooks", false}, {"its callback runs after the reconnect hooks", true}} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				gate, latch := newPassHookGate(), newPassCallbackLatch()
				rig := newPassLifetimeRig(t, question, latch, gate.hold)
				t.Cleanup(gate.open)
				t.Cleanup(latch.open)
				conn, sub, closed := rig.deps.client.Connection(), rig.pass.sub, make(chan struct{})
				sub.SetClosedHandler(func(string) { close(closed) })
				if err := conn.PublishRequest(rig.pass.subject, passLatchReply, []byte(`{}`)); err != nil {
					t.Fatalf("send the message that holds the callback: %v", err)
				}
				testwait.Receive(t, "the hand-over callback to be held", latch.entered)

				rig.reconnect(t, openHub)
				testwait.Receive(t, "the reconnect hooks to be held before the hand-overs' own", gate.entered)
				anybody := rig.asRoleService(t, rig.openURL).service
				if err := anybody.PublishRequest(rig.pass.subject, natsgrant.RoleServiceInbox+".forged", rig.handOver(t, "from anybody")); err != nil {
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
				rig.requireNothingServed(t, "a hand-over that came over an open hub")

				gate.open()
				rig.hooksSettled(t)
				rig.requireRestored(t)
			})
		}
	})
}

func TestAStopDuringAReconnectLeavesNoSubscriptionForHandOvers(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		gate := newPassHookGate()
		rig := newPassLifetimeRig(t, question, io.Discard, gate.hold)
		t.Cleanup(gate.open)
		rig.reconnect(t, guardedHub)
		testwait.Receive(t, "the reconnect hooks to be held before the hand-overs' own", gate.entered)
		rig.pass.drain()
		gate.open()
		rig.hooksSettled(t)
		if !rig.pass.await(testwait.Context(t)) {
			t.Fatal("the stop did not end the subscription")
		}
		rig.requireNoneTaken(t)
	})
}

func TestAnUnconfirmedHandOverSubscriptionClearsItsGaugeUntilTheRetryAnswers(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		hub := startPassOnASilentHub(t, question)
		hub.relay.Move()
		hub.pass.settle(hub.pass.subscribe)
		if !hub.pass.stands.Load() {
			t.Fatal("the confirmed subscription is not shown")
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
		if hub.pass.stands.Load() {
			t.Fatal("an unanswered confirmation still shows the subscription")
		}
		hub.relay.Move()
		hub.clk.Advance(rolePassConfirmPause)
		testwait.Eventually(t, "the existing confirmation retry to restore the subscription gauge", hub.pass.stands.Load)
		requireMalformedRefused(t, hub.roleService(t), question, "a hand-over of nothing on the recovered subscription")
		hub.pass.drain()
		if !hub.pass.await(testwait.Context(t)) {
			t.Fatal("the listener's stop left a confirmation retry running")
		}
	})
}

func TestARefusalAfterAnUnansweredConfirmationIsLogged(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		hub := startPassOnASilentHub(t, question)
		hub.relay.Move()
		hub.pass.settle(hub.pass.subscribe)
		if !hub.pass.stands.Load() {
			t.Fatal("the confirmed subscription is not shown")
		}
		hub.pass.settle(func() error { return errRolePassUnanswered })
		hub.pass.settle(func() error { return errRolePassRefused })
		lines := logLines(hub.logs.String(), hub.pass.name+" refused")
		if hub.pass.stands.Load() || len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) {
			t.Fatalf("after an unanswered confirmation the refused subscription stands %t and logged %q, want false and one error", hub.pass.stands.Load(), lines)
		}
	})
}
