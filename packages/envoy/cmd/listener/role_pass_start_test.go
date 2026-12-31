package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

var passServing = readyzAnswer{code: http.StatusOK, status: "serving"}

const (
	passSubscribed    = "envoy_listener_role_pass_subscribed 1"
	passNotSubscribed = "envoy_listener_role_pass_subscribed 0"
)

func servicePresented(name string) func(string) (string, bool) {
	return func(asked string) (string, bool) { return "/run/envoy/token/nats", asked == name }
}

func readyOf(t *testing.T, client *bus.Client) readyzAnswer {
	t.Helper()
	gate := newStartingGate("v1", logging.NewWithWriter("test-machine", io.Discard))
	gate.open(http.NewServeMux())
	var served atomic.Pointer[listenerDeps]
	served.Store(&listenerDeps{client: client})
	recorder := httptest.NewRecorder()
	readyzHandler(gate, &served).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return readReadyz(t, recorder.Result())
}

func subscribedGauge(met *metrics.Registry) string {
	text := string(met.Text("envoy_listener_role_pass_subscribed"))
	return strings.TrimSpace(text[strings.LastIndex(strings.TrimSpace(text), "\n")+1:])
}

func logLines(logged, text string) []string {
	var found []string
	for line := range strings.Lines(logged) {
		if strings.Contains(line, text) {
			found = append(found, line)
		}
	}
	return found
}

func TestAListenerTakesNoHandOverThatAnAuthServiceDoesNotGuard(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		environment func(string) (string, bool)
		projects    []string
		consumers   *sessionDelivery
		says        string
	}{
		{name: "no credential of its own", environment: testnats.SeedOnly(""), says: "no service credential of its own"},
		{name: "a static user's seed", environment: testnats.SeedOnly("a-seed"), says: "no service credential of its own"},
		{name: "an edge listener", environment: servicePresented(bus.ServiceTokenFileEnvVar), projects: []string{"INFRA"}, says: "edge listener"},
		{name: "a listener beside Dispatch", environment: servicePresented(bus.ServiceTokenFileEnvVar), consumers: &sessionDelivery{noConsumerGrant: true}, says: bus.NoSessionConsumerGrantEnvVar},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newEdgeRigServing(t, row.projects)
			if row.consumers != nil {
				listener.deps.consumers = row.consumers
			}
			logs, met := &logtest.Buffer{}, metrics.New()
			pass := startRolePass(listener.deps, row.environment, newRolePassGauge(met), newListenerRequests(met), logging.NewWithWriter("test-machine", logs))
			if lines := logLines(logs.String(), "role pass"); pass != nil || len(lines) != 1 || !strings.Contains(lines[0], row.says) {
				t.Fatalf("the listener took hand-overs %t and logged %q, want none and one line that says %q", pass != nil, lines, row.says)
			}
			if ready, gauge := readyOf(t, listener.deps.client), subscribedGauge(met); ready != passServing || gauge != passNotSubscribed {
				t.Fatalf("a listener that takes no hand-over answers /readyz with %+v and shows %q, want %+v and %q", ready, gauge, passServing, passNotSubscribed)
			}
			pass.drain()
			if !pass.await(testwait.Context(t)) {
				t.Fatal("a listener that takes no hand-over does not stop")
			}

			service := testnats.Connect(t, listener.url, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
			t.Cleanup(service.Close)
			item := passEnvelope(passRole, "agent", passSender, "unguarded-"+id.New(), "not guarded")
			if _, err := service.RequestWithContext(testwait.Context(t), native.RolePassSubject,
				encodedPass(t, passOf(t, passSession(passSender, "INFRA"), item))); !errors.Is(err, natsgo.ErrNoResponders) {
				t.Fatalf("a hand-over ended with %v, want no listener to take it", err)
			}
			if row.projects != nil || row.consumers != nil {
				return
			}
			holder := startSessionStandIn(t, listener.url, passHolder, answerDone)
			holderToken, token := listener.namedToken(passHolder, "INFRA"), listener.namedToken(passSender, "INFRA")
			requireStatus(t, listener.subscribe(t, holderToken, passHolder), http.StatusOK, "the holder's registration")
			requireStatus(t, listener.call(t, http.MethodPost, holderToken, "/v1/roles/set", messageJSON(t, map[string]any{"session_id": passHolder, "role": passRole}, nil)),
				http.StatusOK, "the holder's claim")
			requireStatus(t, listener.call(t, http.MethodPost, token, publishRoute, routedBody(t, item, nil)), http.StatusOK, "the publish route")
			if frames := receiveFrames(t, holder, 1); frames[0].item.PayloadSummary != item.PayloadSummary {
				t.Fatalf("the holder received %+v, want the message sent on the publish route", frames[0].item)
			}
		})
	}
}

func TestAListenerTakesNoHandOverOnAServerThatAsksForNoCredential(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	service := testnats.Connect(t, uri, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
	t.Cleanup(service.Close)
	for _, credential := range []string{bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar} {
		logs, met := &logtest.Buffer{}, metrics.New()
		pass := startRolePass(&listenerDeps{client: client, delivery: &listenerDeliveryHandlerConfig{}}, servicePresented(credential),
			newRolePassGauge(met), newListenerRequests(met), logging.NewWithWriter("test-machine", logs))
		lines, gauge := logLines(logs.String(), "role pass"), subscribedGauge(met)
		if pass != nil || len(lines) != 1 || !strings.Contains(lines[0], "asks its clients for no credential") || gauge != passNotSubscribed {
			t.Fatalf("with %s on an open server the listener took hand-overs %t, logged %q and shows %q; want none, one line and %q", credential, pass != nil, lines, gauge, passNotSubscribed)
		}
		if _, err := service.RequestWithContext(testwait.Context(t), native.RolePassSubject, []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
			t.Fatalf("a hand-over ended with %v, want no listener to take it", err)
		}
	}
}

type passHub struct {
	*testnatscallout.Hub
	dir      string
	earlier  atomic.Bool
	userLife time.Duration
}

const (
	passListener    = "listener/pass-machine/*"
	passUngranted   = "dispatch/pass-earlier/*"
	passRoleService = "role-service/-/*"
)

var passAccountName = strings.NewReplacer("/*", "", "/-", "", "/", "-")

func passAccount(service string) string {
	return "system:serviceaccount:envoy:" + passAccountName.Replace(service)
}

func startPassHub(t *testing.T, services ...string) *passHub {
	t.Helper()
	return startPassHubDeciding(t, natscallout.Decide, services...)
}

func startPassHubDeciding(t *testing.T, decide natscallout.DecideFunc, services ...string) *passHub {
	t.Helper()
	var listed []string
	for _, service := range services {
		listed = append(listed, service+"="+passAccount(service))
	}
	hub := &passHub{dir: t.TempDir()}
	verify := func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		parts := strings.Split(raw, ".")
		if len(parts) != 3 {
			return "", false, time.Time{}, time.Time{}, errors.New("not a token")
		}
		var claims struct {
			Sub      string
			Iat, Exp int64
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err == nil {
			err = json.Unmarshal(payload, &claims)
		}
		account, expiry := claims.Sub, time.Unix(claims.Exp, 0)
		if account == passAccount(passListener) {
			if hub.earlier.Load() {
				account = passAccount(passUngranted)
			}
			if hub.userLife > 0 {
				expiry = time.Now().Add(hub.userLife)
			}
		}
		return account, false, time.Unix(claims.Iat, 0), expiry, err
	}
	hub.Hub = testnatscallout.StartDeciding(t, strings.Join(listed, " "), verify, decide)
	return hub
}

func (h *passHub) credential(t *testing.T, service string) string {
	t.Helper()
	path := filepath.Join(h.dir, passAccountName.Replace(service))
	if err := os.WriteFile(path, []byte(unsignedServiceToken(passAccount(service))), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (h *passHub) environment(t *testing.T, service string) func(string) (string, bool) {
	t.Helper()
	settings := map[string]string{bus.ServiceTokenFileEnvVar: h.credential(t, service), bus.AllowRemoteEnvVar: "1"}
	return func(name string) (string, bool) {
		value, ok := settings[name]
		return value, ok
	}
}

func (h *passHub) roleService(t *testing.T) *passRig {
	t.Helper()
	option, _ := natscred.RoleService(natscred.ServiceFile(h.credential(t, passRoleService), natscred.ServiceTokenFileEnvVar))
	conn, err := natsgo.Connect(h.URL(), option, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
	if err != nil {
		t.Fatalf("connect as the role service: %v", err)
	}
	t.Cleanup(conn.Close)
	return &passRig{service: conn}
}

func TestTheAuthServicesGrantDecidesWhichListenerTakesHandOvers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		service string
		granted bool
		gauge   string
	}{{passListener, true, passSubscribed}, {"webhook-listener/pass-machine/*", true, passSubscribed}, {passUngranted, false, passNotSubscribed}} {
		t.Run(row.service, func(t *testing.T) {
			t.Parallel()
			hub := startPassHub(t, row.service, passRoleService)
			environment, logs, met := hub.environment(t, row.service), &logtest.Buffer{}, metrics.New()
			client, err := bus.Connect([]string{hub.URL()}, bustest.Answered(t, bus.WithEnvironment(environment))...)
			if err != nil {
				t.Fatalf("connect as %s: %v", row.service, err)
			}
			t.Cleanup(client.Close)
			deps := &listenerDeps{client: client, delivery: &listenerDeliveryHandlerConfig{}}
			startRolePass(deps, environment, newRolePassGauge(met), newListenerRequests(met), logging.NewWithWriter("test-machine", logs))
			testwait.Eventually(t, "the bus client to know whether the subscription stands", func() bool { return client.CoreSubOK() == row.granted })
			lines := logLines(logs.String(), "role pass")
			if ready, gauge := readyOf(t, client), subscribedGauge(met); len(lines) != 1 || ready != passServing || gauge != row.gauge {
				t.Fatalf("%s logged %q, answers /readyz with %+v and shows %q; want one line, %+v and %q", row.service, lines, ready, gauge, passServing, row.gauge)
			}
			answer, err := hub.roleService(t).ask(testwait.Context(t), []byte(`{}`))
			if row.granted {
				if err != nil || answer.status != http.StatusBadRequest {
					t.Fatalf("a hand-over of nothing was answered %+v (%v), want 400 from the listener", answer, err)
				}
				return
			}
			if !errors.Is(err, natsgo.ErrNoResponders) {
				t.Fatalf("a hand-over was answered %+v (%v), want no listener to take it", answer, err)
			}
			for _, want := range []string{`"level":"ERROR"`, native.RolePassSubject, "serves everything else as before", "upgrade the secrets broker", "within 15 minutes"} {
				if !strings.Contains(lines[0], want) {
					t.Fatalf("the refused listener logged %s, want it to say %s", lines[0], want)
				}
			}
		})
	}
}

type silentHub struct {
	*passHub
	relay *testnats.StallRelay
	clk   *clocktest.Fake
	met   *metrics.Registry
	logs  *logtest.Buffer
	conn  *natsgo.Conn
	pass  *rolePass
}

func startPassOnASilentHub(t *testing.T, others ...string) *silentHub {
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
		started <- startRolePass(&listenerDeps{client: client, delivery: &listenerDeliveryHandlerConfig{}, clock: h.clk}, environment,
			newRolePassGauge(h.met), newListenerRequests(h.met), logging.NewWithWriter("test-machine", h.logs))
	}()
	h.leavesAQuestionUnanswered(t)
	h.pass = testwait.Receive(t, "the listener's start, which waits for one question alone", started)
	t.Cleanup(h.pass.drain)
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
	if gauge := subscribedGauge(h.met); gauge != passSubscribed {
		t.Fatalf("the confirmed subscription shows %q, want %q", gauge, passSubscribed)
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
	if gauge := subscribedGauge(h.met); gauge != passNotSubscribed {
		t.Fatalf("an unanswered confirmation still shows %q, want %q", gauge, passNotSubscribed)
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
	hub := startPassOnASilentHub(t)
	reconnected := func() { hub.pass.settle(func() error { return hub.pass.confirm(hub.conn) }) }

	hub.relay.Move()
	reconnected()
	if gauge := subscribedGauge(hub.met); gauge != passSubscribed {
		t.Fatalf("a listener that NATS answered after a reconnect shows %q, want %q", gauge, passSubscribed)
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
	if lines := logLines(hub.logs.String(), "role pass"); len(lines) != 3 {
		t.Fatalf("the listener logged %q, want one line for each time that NATS stopped or began to answer, and none for the stop", lines)
	}
}

func TestASubscriptionThatNATSConfirmsLateIsShownOnceItIs(t *testing.T) {
	t.Parallel()
	hub := startPassOnASilentHub(t)
	relay, met, logs := hub.relay, hub.met, hub.logs
	hub.clk.Advance(rolePassConfirmPause)
	hub.leavesAQuestionUnanswered(t)
	hub.clk.Advance(rolePassConfirmPause)
	lines := logLines(logs.String(), "role pass")
	if gauge := subscribedGauge(met); gauge != passNotSubscribed || len(lines) != 1 || !strings.Contains(lines[0], `"msg":"role pass not confirmed`) {
		t.Fatalf("a listener that NATS has not answered shows %q and logged %q, want %q and one line that says so", gauge, lines, passNotSubscribed)
	}

	relay.Move()
	testwait.Eventually(t, "the listener to show the subscription that NATS has confirmed", func() bool { return subscribedGauge(met) == passSubscribed })
	if lines := logLines(logs.String(), "role pass"); len(lines) != 2 || !strings.Contains(lines[1], `"msg":"role pass subscribed"`) {
		t.Fatalf("the listener logged %q, want one more line, which says that the subscription stands", lines)
	}
	if answer, err := hub.roleService(t).ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusBadRequest {
		t.Fatalf("a hand-over of nothing was answered %+v (%v), want 400 from the listener", answer, err)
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
	pass := startRolePass(&listenerDeps{client: client, delivery: &listenerDeliveryHandlerConfig{}}, environment, newRolePassGauge(met), newListenerRequests(met), logging.NewWithWriter("test-machine", logs))
	t.Cleanup(pass.drain)
	shows := func(gauge string) {
		t.Helper()
		testwait.Eventually(t, "the listener to show "+gauge, func() bool { return subscribedGauge(met) == gauge })
	}
	shows(passSubscribed)

	hub.StopServer(t)
	shows(passNotSubscribed)
	testwait.Eventually(t, "the listener to explain why it takes no hand-over on the open server", func() bool {
		return len(logLines(logs.String(), "asks its clients for no credential")) > 0
	})
	anybody := &passRig{service: testnats.Connect(t, open, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))}
	t.Cleanup(anybody.service.Close)
	if answer, err := anybody.ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusServiceUnavailable {
		t.Fatalf("a hand-over on a server that anybody may use was answered %+v (%v), want 503 from a listener that takes none", answer, err)
	}
	if lines := logLines(logs.String(), "asks its clients for no credential"); len(lines) == 0 || !strings.Contains(lines[0], `"level":"ERROR"`) {
		t.Fatalf("the listener logged %q, want an error that says why it takes none", logs.String())
	}

	hub.StartServer(t)
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatalf("leave the open server: %v", err)
	}
	shows(passSubscribed)
	if answer, err := hub.roleService(t).ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusBadRequest {
		t.Fatalf("a hand-over of nothing on the guarded server was answered %+v (%v), want 400 from a listener that takes it", answer, err)
	}
}

func TestAListenerTakesHandOversFromTheSignInThatGrantsThemAndIsReadyAllTheTime(t *testing.T) {
	t.Parallel()
	hub := startPassHub(t, passListener, passUngranted, passRoleService)
	hub.userLife = 2 * time.Second
	hub.earlier.Store(true)
	environment, logs, met := hub.environment(t, passListener), &logtest.Buffer{}, metrics.New()
	client, err := bus.Connect([]string{hub.URL()}, bustest.Answered(t, bus.WithEnvironment(environment), bus.WithPromptReconnect())...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	startRolePass(&listenerDeps{client: client, delivery: &listenerDeliveryHandlerConfig{}}, environment, newRolePassGauge(met), newListenerRequests(met), logging.NewWithWriter("test-machine", logs))
	service := hub.roleService(t)

	const subscribed, refused = `"msg":"role pass subscribed"`, `"msg":"role pass refused`
	for i, granted := range []bool{false, true, false, true} {
		hub.earlier.Store(!granted)
		wantSubscribed, wantRefused := (i+1)/2, i/2+1
		gauge, ends := passNotSubscribed, "no listener takes it"
		if granted {
			gauge, ends = passSubscribed, "the listener answers it"
		}
		testwait.Eventually(t, "the listener to show "+gauge+" after its next sign-in, and a hand-over to end so that "+ends, func() bool {
			asked, cancel := context.WithTimeout(testwait.Context(t), time.Second)
			defer cancel()
			answer, err := service.ask(asked, []byte(`{}`))
			took := err == nil && answer.status == http.StatusBadRequest
			return subscribedGauge(met) == gauge && took == granted && (granted || errors.Is(err, natsgo.ErrNoResponders)) &&
				len(logLines(logs.String(), subscribed)) >= wantSubscribed && len(logLines(logs.String(), refused)) >= wantRefused
		})
		testwait.Eventually(t, "/readyz to serve", func() bool { return readyOf(t, client) == passServing })
		if got, denied := len(logLines(logs.String(), subscribed)), len(logLines(logs.String(), refused)); got != wantSubscribed || denied != wantRefused {
			t.Fatalf("after %d changes the listener logged %d subscriptions and %d refusals, want %d and %d:\n%s", i, got, denied, wantSubscribed, wantRefused, logs.String())
		}
	}
	if reconnects := client.Connection().Stats().Reconnects; reconnects < 3 {
		t.Fatalf("the listener signed in again %d times, want one for each change", reconnects)
	}
}

func TestAListenerProcessTakesHandOversWithWebhooksAndWithout(t *testing.T) {
	t.Parallel()
	hub := startPassHub(t, "listener/pass-plain/*", "webhook-listener/pass-webhooks/*", passRoleService)
	if err := bustest.Provision(hub.Admin(t), 1); err != nil {
		t.Fatalf("provision the hub's buckets: %v", err)
	}
	binary, service := cmdtest.Build(t, "envoy-listener"), hub.roleService(t)
	for _, row := range []struct {
		kind, machine, role string
		env                 []string
	}{
		{"listener", "pass-plain", "legion-infra-infra-21-reviewer", nil},
		{"webhook-listener", "pass-webhooks", "legion-infra-infra-22-reviewer", []string{"ENVOY_WEBHOOKS=github,slack",
			"ENVOY_GITHUB_WEBHOOK_SECRET=" + ciLaneSecret, "ENVOY_SLACK_SIGNING_SECRET=slack-secret", "ENVOY_REVIEWER_APP_ID=1"}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			env := append([]string{bus.ServiceTokenFileEnvVar + "=" + hub.credential(t, row.kind+"/"+row.machine+"/*"), bus.AllowRemoteEnvVar + "=1"}, row.env...)
			listener := startListenerProcessAsIs(t, binary, hub.URL(), row.machine, env...)
			listener.waitHealthy(t)
			const opened, subscribed = `"msg":"envoy-listener /v1 open"`, `"msg":"role pass subscribed"`
			listener.WaitForOutput(t, subscribed)
			if output := listener.Output.String(); !strings.Contains(output, opened) || strings.Index(output, opened) > strings.Index(output, subscribed) {
				t.Fatalf("the listener took role sends before it opened its own routes:\n%s", output)
			}
			testwait.Eventually(t, "the listener to be ready", func() bool {
				status, _ := callListener(t, listener.port, http.MethodGet, "/readyz", "")
				return status == http.StatusOK
			})
			if status, text := callListener(t, listener.port, http.MethodGet, "/metrics", ""); status != http.StatusOK || !strings.Contains(text, passSubscribed+"\n") {
				t.Fatalf("/metrics answered %d without %q:\n%s", status, passSubscribed, text)
			}

			item := passEnvelope(row.role, "agent", passSender, "process-"+id.New(), "through a real listener")
			kept := service.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "the hand-over", http.StatusAccepted)
			status, body := callListener(t, listener.port, http.MethodPost, publishRoute, routedBody(t, item, nil))
			again, err := readPassed(status, 0, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			again.requireOwnRepeat(t, "the same message over the publish route", kept.taken.EventID)

			if err := listener.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatalf("stop the listener: %v", err)
			}
			listener.WaitExit(t, "SIGTERM")
			if output := listener.Output.String(); !strings.Contains(output, `"msg":"envoy-listener shutdown complete"`) || strings.Contains(output, "still running at shutdown") {
				t.Fatalf("the listener did not stop in order:\n%s", output)
			}
			next := encodedPass(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(row.role, "agent", passSender, "stopped-"+id.New(), "after the stop")))
			if answer, err := service.ask(testwait.Context(t), next); !errors.Is(err, natsgo.ErrNoResponders) {
				t.Fatalf("a hand-over after the stop was answered %+v (%v), want no listener to take it", answer, err)
			}
		})
	}
	stored, err := hub.Admin(t).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"legion-infra-infra-21-reviewer", "legion-infra-infra-22-reviewer"} {
		info, err := stored.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.KeptRoleSubject(role)})
		if err != nil || info.State.Subjects[bus.KeptRoleSubject(role)] != 1 {
			t.Fatalf("the stream holds %v (%v) for %s, want one message", info, err, contracts.RoleTopicPrefix+role)
		}
	}
}

func TestAListenerProcessWithoutTheHandOversGrantServesItsOtherRoutes(t *testing.T) {
	t.Parallel()
	const machine, role = "pass-refused", "legion-infra-infra-23-reviewer"
	hub := startPassHubDeciding(t, testnatscallout.WithoutSubscription(native.RolePassSubject), "listener/"+machine+"/*", passRoleService)
	if err := bustest.Provision(hub.Admin(t), 1); err != nil {
		t.Fatalf("provision the hub's buckets: %v", err)
	}
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), hub.URL(), machine,
		bus.ServiceTokenFileEnvVar+"="+hub.credential(t, "listener/"+machine+"/*"), bus.AllowRemoteEnvVar+"=1")
	listener.waitHealthy(t)
	listener.WaitForOutput(t, `"msg":"role pass refused`)
	if _, err := hub.roleService(t).ask(testwait.Context(t), []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a hand-over ended with %v, want no listener to take it", err)
	}
	testwait.Eventually(t, "the listener to be ready", func() bool {
		status, _ := callListener(t, listener.port, http.MethodGet, "/readyz", "")
		return status == http.StatusOK
	})
	holder := claimRoleThrough(t, listener, role)
	item := passEnvelope(role, "agent", passSender, "refused-"+id.New(), "past a refused listener")
	if status, body := callListener(t, listener.port, http.MethodPost, publishRoute, routedBody(t, item, nil)); status != http.StatusOK || !strings.Contains(body, holder) {
		t.Fatalf("the publish route answered %d %s, want 200 naming the holder %s", status, body, holder)
	}
	if status, text := callListener(t, listener.port, http.MethodGet, "/metrics", ""); status != http.StatusOK || !strings.Contains(text, passNotSubscribed+"\n") {
		t.Fatalf("/metrics answered %d without %q:\n%s", status, passNotSubscribed, text)
	}
}
