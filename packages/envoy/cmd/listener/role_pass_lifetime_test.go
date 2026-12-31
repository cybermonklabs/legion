package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const (
	guardedHub = `authorization { user: "pass-test", password: "pass-test" }`
	openHub    = ""

	passAdmittedRole = "legion-infra-infra-10-reviewer"
)

var errPassHook = errors.New("an earlier reconnect hook failed")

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
	r.reconnectListener(t, guarded)
}

func (r *passLifetimeRig) reconnectListener(t *testing.T, guarded bool) {
	t.Helper()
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

func (r *passLifetimeRig) requireRefused(t *testing.T, what, code string) {
	t.Helper()
	if err := r.deps.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the listener's subscriptions: %v", err)
	}
	item := passEnvelope(passRole, "agent", passSender, "refused-"+id.New(), "to a listener that takes none now")
	r.asRoleService(t, r.guardedURL).send(t, passOf(t, passSession(passSender, "INFRA"), item)).requireCode(t, what, code)
	if copies := r.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("%s stored %+v, want nothing", what, copies)
	}
}

func (r *passLifetimeRig) holdAnAnswer(t *testing.T, message string) (held <-chan struct{}, release func()) {
	t.Helper()
	holds, gate := make(chan struct{}), make(chan struct{})
	hold := sync.OnceFunc(func() { close(holds) })
	delivery := *r.deps.delivery
	keep := delivery.keepPublish
	delivery.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, kept bus.Keep) (bus.StoredAck, error) {
		ack, err := keep(ctx, subject, item, msgID, kept)
		if item.PayloadSummary == message {
			hold()
			<-gate
		}
		return ack, err
	}
	r.deps.delivery = &delivery
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return holds, release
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

func (g *passHookGate) holdThenFail(client *bus.Client) {
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		select {
		case g.entered <- struct{}{}:
		default:
		}
		<-g.opened
		return errPassHook
	})
}

func (g *passHookGate) fail(client *bus.Client) {
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		select {
		case <-g.opened:
			return nil
		default:
		}
		select {
		case g.entered <- struct{}{}:
		default:
		}
		return errPassHook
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
	rig.asRoleService(t, rig.openURL).send(t, forged).requireCode(t, "a hand-over over the open hub", listenerwire.CodeRolePassUnavailable)
	rig.requireNothingStored(t)
	if gauge, ready := subscribedGauge(rig.met), readyOf(t, rig.deps.client); gauge != passNotSubscribed || ready != passServing {
		t.Fatalf("on the open hub the listener shows %q and answers /readyz with %+v, want %q and %+v", gauge, ready, passNotSubscribed, passServing)
	}
	if lines := logLines(logs.String(), "role pass stopped"); len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) || !strings.Contains(lines[0], "asks its clients for no credential") {
		t.Fatalf("the listener logged %q, want one error that says why it takes no hand-over", lines)
	}

	if _, err := rig.deps.client.SubscribeCore(native.RolePassSubject, rig.pass.take, native.RolePassQueue); err != nil {
		t.Fatalf("subscribe on the open hub: %v", err)
	}
	if err := rig.deps.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription on the open hub: %v", err)
	}
	rig.asRoleService(t, rig.openURL).send(t, forged).requireCode(t, "a hand-over over the open hub on a subscription of the present connection", listenerwire.CodeRolePassUnavailable)
	rig.requireNothingStored(t)
	refusals := passLines(t, logs.String(), map[string]any{"msg": "listener publish", "outcome": listenerwire.CodeRolePassUnavailable})
	if len(refusals) == 0 || slices.ContainsFunc(refusals, func(line map[string]any) bool { return line["principal"] != "" || line["publication_id"] != nil }) {
		t.Fatalf("the refusals over the open hub are logged as %v, want at least one and none that names the caller it claims", refusals)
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
			guarded := rig.asRoleService(t, rig.guardedURL).service
			answers, err := guarded.SubscribeSync(natsgrant.RoleServiceInbox + ".forged")
			if err != nil {
				t.Fatalf("listen for the answer to the queued hand-over: %v", err)
			}
			if err := guarded.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush the subscription for that answer: %v", err)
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
			if !row.hooksFirst {
				reply, err := answers.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatalf("receive the answer to the queued hand-over: %v", err)
				}
				answer, err := readPassAnswer(reply)
				if err != nil {
					t.Fatal(err)
				}
				answer.requireCode(t, "the hand-over queued on the open hub", listenerwire.CodeRolePassUnavailable)
			}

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
	hub.losesItsConfirmation(t)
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

func TestAFinalAnswerAfterAnUnansweredConfirmationIsLogged(t *testing.T) {
	t.Parallel()
	const refused, stopped = "role pass refused", "role pass stopped"
	for _, row := range []struct {
		name, says string
		open       bool
	}{
		{name: "NATS refuses the subscription", says: refused},
		{name: "the server asks for no credential", says: stopped, open: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var others []string
			if row.open {
				_, open := testnats.Start(t)
				others = append(others, open)
			}
			hub := startPassOnASilentHub(t, others...)
			hub.losesItsConfirmation(t)
			requireFinal := func(says string) {
				t.Helper()
				lines := logLines(hub.logs.String(), says)
				if gauge := subscribedGauge(hub.met); gauge != passNotSubscribed || len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) {
					t.Fatalf("after an unanswered confirmation the listener shows %q and logged %q, want %q and one error that says %q", gauge, lines, passNotSubscribed, says)
				}
			}
			hub.earlier.Store(!row.open)
			hub.signsInAgain(t)
			hub.asksNoMore(t, "the confirmation retry to finish after the final answer")
			requireFinal(row.says)
			if row.open {
				hub.earlier.Store(true)
				hub.signsInAgain(t)
				requireFinal(refused)
			}
			hub.pass.drain()
			if !hub.pass.await(testwait.Context(t)) {
				t.Fatal("the listener's stop left a confirmation retry running")
			}
		})
	}
}

func TestAReconnectClearsTheSubscriptionGaugeUntilTheHandOversOwnHookRuns(t *testing.T) {
	t.Parallel()
	gate, logs := newPassHookGate(), &logtest.Buffer{}
	rig := newPassLifetimeRig(t, logs, gate.hold)
	t.Cleanup(gate.open)
	if gauge := subscribedGauge(rig.met); gauge != passSubscribed {
		t.Fatalf("before the reconnect the listener shows %q, want %q; the test proves nothing", gauge, passSubscribed)
	}
	rig.reconnect(t, guardedHub)
	testwait.Receive(t, "the reconnect hooks to reach the earlier hook", gate.entered)
	if gauge, ready := subscribedGauge(rig.met), readyOf(t, rig.deps.client); gauge != passNotSubscribed || ready != passServing {
		t.Fatalf("while an earlier reconnect hook still runs the listener shows %q and answers /readyz with %+v, want %q and %+v", gauge, ready, passNotSubscribed, passServing)
	}
	rig.requireRefused(t, "a valid hand-over while an earlier reconnect hook still runs", listenerwire.CodeRolePassUnavailable)
	if lines := passLines(t, logs.String(), map[string]any{"msg": "listener publish", "outcome": listenerwire.CodeRolePassUnavailable}); len(lines) != 1 {
		t.Fatalf("the refused hand-over has %d lines with the outcome %s, want one:\n%s", len(lines), listenerwire.CodeRolePassUnavailable, logs.String())
	}
	testwait.Eventually(t, "the listener to log why it takes no role send while an earlier reconnect hook still runs", func() bool {
		return len(logLines(logs.String(), passInterrupted)) > 0
	})
	gate.open()
	rig.hooksSettled(t)
	rig.requireRestored(t)
	requireOneReconnect(t, logs)
}

func TestAFailedEarlierReconnectHookDoesNotKeepTheListenerFromHandOvers(t *testing.T) {
	t.Parallel()
	gate, logs := newPassHookGate(), &logtest.Buffer{}
	rig := newPassLifetimeRig(t, logs, gate.fail)
	t.Cleanup(gate.open)
	rig.reconnect(t, guardedHub)
	testwait.Receive(t, "the reconnect hooks to reach the earlier hook", gate.entered)
	testwait.Eventually(t, "the listener to subscribe again although the earlier reconnect hook fails", func() bool {
		return len(logLines(logs.String(), passInterrupted)) > 0 && subscribedGauge(rig.met) == passSubscribed
	})
	item := passEnvelope(passRole, "agent", passSender, "beside-a-failed-hook-"+id.New(), "while the earlier hook fails")
	rig.asRoleService(t, rig.guardedURL).send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "a hand-over while the earlier reconnect hook fails", http.StatusAccepted)
	if copies := rig.keptCopies(t, passRole); len(copies) != 1 {
		t.Fatalf("a hand-over while the earlier reconnect hook fails stored %+v, want one copy", copies)
	}
	rig.requireEarlierHookFails(t)
	gate.open()
	rig.hooksSettled(t)
	rig.requireRestored(t)
	requireOneReconnect(t, logs)
}

func TestAFailedEarlierReconnectHookLetsNoHandOverInOverAnOpenHub(t *testing.T) {
	t.Parallel()
	gate, logs := newPassHookGate(), &logtest.Buffer{}
	rig := newPassLifetimeRig(t, logs, gate.fail)
	t.Cleanup(gate.open)
	rig.reconnect(t, openHub)
	testwait.Receive(t, "the reconnect hooks to reach the earlier hook", gate.entered)
	testwait.Eventually(t, "the listener to log that the server asks for no credential", func() bool {
		return len(logLines(logs.String(), "role pass stopped")) > 0
	})
	forged := passOf(t, passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "open-"+id.New(), "from anybody"))
	rig.asRoleService(t, rig.openURL).send(t, forged).requireCode(t, "a hand-over over the open hub while the earlier reconnect hook fails", listenerwire.CodeRolePassUnavailable)
	rig.requireNothingStored(t)
	if gauge := subscribedGauge(rig.met); gauge != passNotSubscribed {
		t.Fatalf("on the open hub, while the earlier reconnect hook fails, the listener shows %q, want %q", gauge, passNotSubscribed)
	}
	rig.requireEarlierHookFails(t)
	gate.open()
	rig.reconnect(t, guardedHub)
	rig.hooksSettled(t)
	rig.requireRestored(t)
}

func (r *passLifetimeRig) requireEarlierHookFails(t *testing.T) {
	t.Helper()
	if _, err := r.deps.client.HookStall(); !errors.Is(err, errPassHook) {
		t.Fatalf("the reconnect hooks report %v, want the earlier hook's failure; the test proves nothing", err)
	}
}

const passInterrupted = `"msg":"role pass interrupted`

func requireOneReconnect(t *testing.T, logs *logtest.Buffer) {
	t.Helper()
	lost, confirmed := logLines(logs.String(), passInterrupted), logLines(logs.String(), `"msg":"role pass subscribed"`)
	if len(lost) != 1 || len(confirmed) != 1 {
		t.Fatalf("over one reconnect the listener logged the interruptions %q and the subscriptions %q, want one of each", lost, confirmed)
	}
}
