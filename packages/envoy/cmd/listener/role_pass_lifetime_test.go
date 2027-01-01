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
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	guardedHub = `authorization { user: "pass-test", password: "pass-test" }`
	openHub    = ""

	passAdmittedRole = "legion-infra-infra-10-reviewer"
)

var errPassHook = errors.New("an earlier reconnect hook failed")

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

func (r *passLifetimeRig) handOver(t *testing.T, role, words string) []byte {
	t.Helper()
	if !r.question {
		return encodedPass(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(role, "agent", passSender, "lifetime-"+id.New(), words)))
	}
	body, err := native.EncodeRolePassRead(native.RolePassRead{Role: role, Project: "INFRA", Caller: passDispatch()})
	if err != nil {
		t.Fatalf("encode the question: %v", err)
	}
	return body
}

func (r *passLifetimeRig) serves(ctx context.Context, service *passRig, body []byte) error {
	if !r.question {
		answer, err := service.ask(ctx, body)
		if err == nil && answer.status != http.StatusAccepted {
			err = fmt.Errorf("answered %d %s, want %d", answer.status, answer.body, http.StatusAccepted)
		}
		return err
	}
	message, err := service.service.RequestWithContext(ctx, r.pass.subject, body)
	if err != nil {
		return err
	}
	answer, err := native.DecodeRoleLeaseRead(message.Data)
	if err == nil && answer.Result != native.LeaseResultNoLease {
		err = fmt.Errorf("answered %+v, want that nobody holds the role", answer)
	}
	return err
}

func (r *passLifetimeRig) requireServed(t *testing.T, service *passRig, what string) {
	t.Helper()
	if err := r.serves(testwait.Context(t), service, r.handOver(t, passRole, what)); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (r *passLifetimeRig) startHandOver(t *testing.T, service *passRig, role, words string) <-chan error {
	t.Helper()
	body, ctx := r.handOver(t, role, words), testwait.Context(t)
	ended := make(chan error, 1)
	go func() { ended <- r.serves(ctx, service, body) }()
	return ended
}

func (r *passLifetimeRig) requireEndedServed(t *testing.T, ended <-chan error, role, what string) {
	t.Helper()
	if err := testwait.Receive(t, what+" to be answered", ended); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if copies := r.keptCopies(t, role); !r.question && len(copies) != 1 {
		t.Fatalf("%s stored %+v, want one copy", what, copies)
	}
}

func (r *passLifetimeRig) requireTurnedAway(t *testing.T, service *passRig, what, code string) {
	t.Helper()
	if err := r.deps.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the listener's subscriptions: %v", err)
	}
	reply, err := service.service.RequestWithContext(testwait.Context(t), r.pass.subject, r.handOver(t, passRole, what))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	r.requireTurnsAway(t, reply, what, code)
}

func (r *passLifetimeRig) requireTurnsAway(t *testing.T, reply *natsgo.Msg, what, code string) {
	t.Helper()
	if !r.question {
		answer, err := readPassAnswer(reply)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		answer.requireCode(t, what, code)
		return
	}
	if answer, err := native.DecodeRoleLeaseRead(reply.Data); err != nil || answer.Result != native.LeaseResultUnavailable || answer.RetryAfterMs != uint64(roleQuestionLater.Milliseconds()) {
		t.Fatalf("%s answered %s (%v), want unavailable and a retry after %s", what, reply.Data, err, roleQuestionLater)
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
	r.requireNothingServedBeside(t, 0, what)
}

func (r *passLifetimeRig) requireNothingServedBeside(t *testing.T, admitted int64, what string) {
	t.Helper()
	if copies := r.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("%s stored %+v, want nothing", what, copies)
	}
	series := fmt.Sprintf(`envoy_listener_requests_total{credential=%q,path=%q}`, credentialRolePass, r.pass.subject)
	if served := max(counterValue(t, string(r.met.Text("envoy_listener_requests_total")), series), 0); served != admitted {
		t.Fatalf("%s: the listener served %d hand-overs, want %d", what, served, admitted)
	}
}

func (r *passLifetimeRig) requireNoneTaken(t *testing.T) {
	t.Helper()
	service := r.asRoleService(t, r.guardedURL).service
	if _, err := service.RequestWithContext(testwait.Context(t), r.pass.subject, []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a hand-over after the stop ended with %v, want no listener to take it", err)
	}
}

func (r *passLifetimeRig) holdAdmitted(t *testing.T, role string) (held <-chan struct{}, release func()) {
	t.Helper()
	holds, gate := make(chan struct{}), make(chan struct{})
	hold := sync.OnceFunc(func() { close(holds) })
	serve := r.pass.serve
	r.pass.serve = func(p *rolePass, msg *natsgo.Msg, arrived time.Time) {
		if bytes.Contains(msg.Data, []byte(role)) {
			hold()
			<-gate
			arrived = p.deps.clk().Now()
		}
		serve(p, msg, arrived)
	}
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return holds, release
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
	onEachHandOver(t, func(t *testing.T, question bool) {
		logs := &logtest.Buffer{}
		rig := newPassLifetimeRig(t, question, logs, func(*bus.Client) {})
		rig.reconnect(t, openHub)
		rig.hooksSettled(t)

		rig.requireTurnedAway(t, rig.asRoleService(t, rig.openURL), "a hand-over over the open hub", listenerwire.CodeRolePassUnavailable)
		rig.requireNothingServed(t, "a hand-over that came over an open hub")
		if stands, ready := rig.pass.stands.Load(), readyOf(t, rig.deps.client); stands || ready != passServing {
			t.Fatalf("on the open hub the subscription stands %t and /readyz answers %+v, want false and %+v", stands, ready, passServing)
		}
		if lines := logLines(logs.String(), rig.pass.name+" stopped"); len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) || !strings.Contains(lines[0], "asks its clients for no credential") {
			t.Fatalf("the listener logged %q, want one error that says why it takes no hand-over", lines)
		}

		if _, err := rig.deps.client.SubscribeCore(rig.pass.subject, rig.pass.take, native.RolePassQueue); err != nil {
			t.Fatalf("subscribe on the open hub: %v", err)
		}
		if err := rig.deps.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the subscription on the open hub: %v", err)
		}
		rig.requireTurnedAway(t, rig.asRoleService(t, rig.openURL), "a hand-over over the open hub on a subscription of the present connection", listenerwire.CodeRolePassUnavailable)
		rig.requireNothingServed(t, "a hand-over over the open hub on a subscription of the present connection")
		if !question {
			refusals := passLines(t, logs.String(), map[string]any{"msg": "listener publish", "outcome": listenerwire.CodeRolePassUnavailable})
			if len(refusals) == 0 || slices.ContainsFunc(refusals, func(line map[string]any) bool { return line["principal"] != "" || line["publication_id"] != nil }) {
				t.Fatalf("the refusals over the open hub are logged as %v, want at least one and none that names the caller it claims", refusals)
			}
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
				conn, sub, closed := rig.deps.client.Connection(), rig.pass.sub, rig.pass.closed
				if err := conn.PublishRequest(rig.pass.subject, passLatchReply, []byte(`{}`)); err != nil {
					t.Fatalf("send the message that holds the callback: %v", err)
				}
				testwait.Receive(t, "the hand-over callback to be held", latch.entered)

				rig.reconnect(t, openHub)
				testwait.Receive(t, "the reconnect hooks to be held before the hand-overs' own", gate.entered)
				anybody := rig.asRoleService(t, rig.openURL).service
				if err := anybody.PublishRequest(rig.pass.subject, natsgrant.RoleServiceInbox+".forged", rig.handOver(t, passRole, "from anybody")); err != nil {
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
				rig.requireNothingServed(t, "a hand-over that came over an open hub")
				if !row.hooksFirst {
					reply, err := answers.NextMsgWithContext(testwait.Context(t))
					if err != nil {
						t.Fatalf("receive the answer to the queued hand-over: %v", err)
					}
					rig.requireTurnsAway(t, reply, "the hand-over queued on the open hub", listenerwire.CodeRolePassUnavailable)
				}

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
		hub.losesItsConfirmation(t)
		hub.clk.Advance(rolePassConfirmPause)
		testwait.Eventually(t, "the existing confirmation retry to restore the subscription gauge", hub.pass.stands.Load)
		requireMalformedRefused(t, hub.roleService(t), question, "a hand-over of nothing on the recovered subscription")
		hub.pass.drain()
		if !hub.pass.await(testwait.Context(t)) {
			t.Fatal("the listener's stop left a confirmation retry running")
		}
	})
}

func TestAFinalAnswerAfterAnUnansweredConfirmationIsLogged(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		for _, row := range []struct {
			name, says string
			open       bool
		}{
			{name: "NATS refuses the subscription", says: "refused"},
			{name: "the server asks for no credential", says: "stopped", open: true},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				var others []string
				if row.open {
					_, open := testnats.Start(t)
					others = append(others, open)
				}
				hub := startPassOnASilentHub(t, question, others...)
				hub.losesItsConfirmation(t)
				requireFinal := func(says string) {
					t.Helper()
					lines := logLines(hub.logs.String(), hub.pass.name+" "+says)
					if hub.pass.stands.Load() || len(lines) != 1 || !strings.Contains(lines[0], `"level":"ERROR"`) {
						t.Fatalf("after an unanswered confirmation the subscription stands %t and logged %q, want false and one %s error", hub.pass.stands.Load(), lines, says)
					}
				}
				hub.earlier.Store(!row.open)
				hub.signsInAgain(t)
				hub.asksNoMore(t, "the confirmation retry to finish after the final answer")
				requireFinal(row.says)
				if row.open {
					hub.earlier.Store(true)
					hub.signsInAgain(t)
					requireFinal("refused")
				}
				hub.pass.drain()
				if !hub.pass.await(testwait.Context(t)) {
					t.Fatal("the listener's stop left a confirmation retry running")
				}
			})
		}
	})
}

func TestAReconnectClearsTheSubscriptionGaugeUntilTheHandOversOwnHookRuns(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		gate, logs := newPassHookGate(), &logtest.Buffer{}
		rig := newPassLifetimeRig(t, question, logs, gate.hold)
		t.Cleanup(gate.open)
		if !rig.pass.stands.Load() {
			t.Fatal("the subscription is not confirmed before the reconnect; the test proves nothing")
		}
		rig.reconnect(t, guardedHub)
		testwait.Receive(t, "the reconnect hooks to reach the earlier hook", gate.entered)
		if stands, ready := rig.pass.stands.Load(), readyOf(t, rig.deps.client); stands || ready != passServing {
			t.Fatalf("while an earlier reconnect hook still runs the subscription stands %t and /readyz answers %+v, want false and %+v", stands, ready, passServing)
		}
		rig.requireTurnedAway(t, rig.asRoleService(t, rig.guardedURL), "a valid hand-over while an earlier reconnect hook still runs", listenerwire.CodeRolePassUnavailable)
		rig.requireNothingServed(t, "a hand-over before the guarded recovery")
		if lines := passLines(t, logs.String(), map[string]any{"msg": "listener publish", "outcome": listenerwire.CodeRolePassUnavailable}); !question && len(lines) != 1 {
			t.Fatalf("the refused hand-over has %d lines with the outcome %s, want one:\n%s", len(lines), listenerwire.CodeRolePassUnavailable, logs.String())
		}
		testwait.Eventually(t, "the listener to log the interrupted hand-over connection", func() bool {
			return rig.interrupted(logs)
		})
		gate.open()
		rig.hooksSettled(t)
		rig.requireRestored(t)
		rig.requireOneReconnect(t, logs)
	})
}

func TestAFailedEarlierReconnectHookDoesNotKeepTheListenerFromHandOvers(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		gate, logs := newPassHookGate(), &logtest.Buffer{}
		rig := newPassLifetimeRig(t, question, logs, gate.fail)
		t.Cleanup(gate.open)
		rig.reconnect(t, guardedHub)
		testwait.Receive(t, "the reconnect hooks to reach the earlier hook", gate.entered)
		testwait.Eventually(t, "the listener to subscribe again although the earlier reconnect hook fails", func() bool {
			return rig.interrupted(logs) && rig.pass.stands.Load()
		})
		rig.requireServed(t, rig.asRoleService(t, rig.guardedURL), "a hand-over while the earlier reconnect hook fails")
		if copies, want := rig.keptCopies(t, passRole), map[bool]int{false: 1, true: 0}[question]; len(copies) != want {
			t.Fatalf("a hand-over while the earlier reconnect hook fails left %+v stored, want %d copies", copies, want)
		}
		rig.requireEarlierHookFails(t)
		gate.open()
		rig.hooksSettled(t)
		rig.requireRestored(t)
		rig.requireOneReconnect(t, logs)
	})
}

func TestAFailedEarlierReconnectHookLetsNoHandOverInOverAnOpenHub(t *testing.T) {
	t.Parallel()
	onEachHandOver(t, func(t *testing.T, question bool) {
		gate, logs := newPassHookGate(), &logtest.Buffer{}
		rig := newPassLifetimeRig(t, question, logs, gate.fail)
		t.Cleanup(gate.open)
		rig.reconnect(t, openHub)
		testwait.Receive(t, "the reconnect hooks to reach the earlier hook", gate.entered)
		testwait.Eventually(t, "the listener to log that the server asks for no credential", func() bool {
			return len(logLines(logs.String(), rig.pass.name+" stopped")) > 0
		})
		rig.requireTurnedAway(t, rig.asRoleService(t, rig.openURL), "a hand-over over the open hub while the earlier reconnect hook fails", listenerwire.CodeRolePassUnavailable)
		rig.requireNothingServed(t, "a hand-over that came over an open hub")
		if rig.pass.stands.Load() {
			t.Fatal("on the open hub, while the earlier reconnect hook fails, the subscription stands")
		}
		rig.requireEarlierHookFails(t)
		gate.open()
		rig.reconnect(t, guardedHub)
		rig.hooksSettled(t)
		rig.requireRestored(t)
	})
}

func TestARefusalHandledAfterTheConfirmationEndsTheHandOvers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before bool
	}{
		{name: "once the listener has taken the answer"},
		{name: "before the listener has taken the answer", before: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, address := testnats.StartConfig(t, fmt.Sprintf(`authorization { users: [ { user: "pass-test", password: "pass-test", permissions: {
				publish: ">", subscribe: { allow: ">", deny: %q } } } ] }`, native.RolePassSubject), []string{"-js"}, false)
			rig := newPrivateRigWith(t, privateRigOptions{url: strings.Replace(address, "nats://", "nats://pass-test:pass-test@", 1)})
			client, conn := rig.deps.client, rig.deps.client.Connection()
			gate, handled := make(chan struct{}), make(chan error, 16)
			release := sync.OnceFunc(func() { close(gate) })
			t.Cleanup(release)
			handle := conn.ErrorHandler()
			conn.SetErrorHandler(func(nc *natsgo.Conn, sub *natsgo.Subscription, err error) {
				if errors.Is(err, natsgo.ErrPermissionViolation) {
					<-gate
				}
				handle(nc, sub, err)
				handled <- err
			})
			slowConsumer(t, conn)
			testwait.Receive(t, "the client to handle the first slow consumer", handled)

			var logs logtest.Buffer
			pass := newRolePass(rig.deps, newRolePassGauge(rig.met), newListenerRequests(rig.met), logging.NewWithWriter("test-machine", &logs))
			t.Cleanup(func() {
				pass.drain()
				pass.await(testwait.Context(t))
			})
			pass.followConnection()
			pass.settle(func() error {
				lifetime, err := guardedRolePassLifetime(client)
				if err != nil {
					return err
				}
				if err := pass.receiveOn(lifetime); err != nil {
					return err
				}
				if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
					return err
				}
				slowConsumer(t, conn)
				if err := pass.confirm(conn); err != nil {
					t.Errorf("a refusal between two slow consumers answers the confirmation with %v; the test proves nothing", err)
				}
				if row.before {
					release()
					testwait.Eventually(t, "the client to handle the refusal", func() bool { return !client.CoreSubOK(native.RolePassSubject) })
				}
				return nil
			})
			release()
			testwait.Eventually(t, "the listener to say that it takes no hand-over", func() bool {
				return !pass.stands.Load() && len(logLines(logs.String(), `"msg":"role pass refused`)) == 1
			})
		})
	}
}

func slowConsumer(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	subject := conn.NewInbox()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe the slow consumer: %v", err)
	}
	if err := sub.SetPendingLimits(1, -1); err != nil {
		t.Fatalf("limit the slow consumer: %v", err)
	}
	for range 3 {
		if err := conn.Publish(subject, nil); err != nil {
			t.Fatalf("publish past the slow consumer's limit: %v", err)
		}
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil || !errors.Is(conn.LastError(), natsgo.ErrSlowConsumer) {
		t.Fatalf("flush past the slow consumer's limit: %v, last error %v, want none and the slow consumer's", err, conn.LastError())
	}
}

func (r *passLifetimeRig) requireEarlierHookFails(t *testing.T) {
	t.Helper()
	if _, err := r.deps.client.HookStall(); !errors.Is(err, errPassHook) {
		t.Fatalf("the reconnect hooks report %v, want the earlier hook's failure; the test proves nothing", err)
	}
}

func (r *passLifetimeRig) interrupted(logs *logtest.Buffer) bool {
	return len(logLines(logs.String(), `"msg":"`+r.pass.name+" interrupted")) > 0
}

func (r *passLifetimeRig) requireOneReconnect(t *testing.T, logs *logtest.Buffer) {
	t.Helper()
	lost, confirmed := logLines(logs.String(), `"msg":"`+r.pass.name+" interrupted"), logLines(logs.String(), `"msg":"`+r.pass.name+` subscribed"`)
	if len(lost) != 1 || len(confirmed) != 1 {
		t.Fatalf("over one reconnect the listener logged the interruptions %q and the subscriptions %q, want one of each", lost, confirmed)
	}
}
