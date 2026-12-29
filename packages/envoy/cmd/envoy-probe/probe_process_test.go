package main

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/cmd/envoy-probe/probe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from what the probe serves now")

var servedSeriesFile = filepath.Join("testdata", "served-series.txt")

// The probe registers its session and its sender on the listener its settings name, each as one
// live registration naming the probe's client instance, and claims its role for its session as
// that instance. It registers both again every heartbeat on the real clock, while its own clock
// never moves (the build's heartbeat is a second). Through its control it releases the claim, and
// claims at no heartbeat after it, then claims the role again.
func TestTheProbeRegistersItsSessionAndClaimsItsRole(t *testing.T) {
	t.Parallel()
	s := startStack(t, "probe-registers")
	options := s.probeOn(t, probeBinary(t, true, "github.com/cybermonklabs/legion/packages/envoy/cmd/envoy-probe/probe.heartbeatBuild=1s"), "ses_probe_registers", true)
	p := startProbe(t, options)
	ready := p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	if ready.Session != options.session || ready.Sender != options.sender || ready.Role != options.role {
		t.Fatalf("the probe says it is ready as %+v, want session %s, sender %s and role %s", ready, options.session, options.sender, options.role)
	}
	start := p.clock(t).Now

	var holder listenerwire.RoleHolder
	if status := s.call(t, http.MethodGet, "/v1/roles/"+options.role, nil, &holder); status != http.StatusOK || holder.Holder != options.session || holder.ClientInstanceID == "" {
		t.Fatalf("GET /v1/roles/%s answered %d %+v, want its holder %s with a client instance", options.role, status, holder, options.session)
	}
	registration := func(session string) listenerwire.SessionRegistration {
		t.Helper()
		var answer listenerwire.SessionRegistration
		if status := s.call(t, http.MethodGet, "/v1/registry/"+session+"?view=registration", nil, &answer); status != http.StatusOK {
			t.Fatalf("GET /v1/registry/%s answered %d", session, status)
		}
		return answer
	}
	for _, session := range []string{options.session, options.sender} {
		if r := registration(session); r.State != "live" || r.ClientInstanceID != holder.ClientInstanceID {
			t.Fatalf("the registration of %s is %+v, want live under the claim's client instance %s", session, r, holder.ClientInstanceID)
		}
	}
	heartbeat := func(session string) {
		t.Helper()
		before := registration(session).UpdatedAt
		testwait.Until(t, "a later registration of "+session+" on the real clock", func() (int64, bool) {
			after := registration(session).UpdatedAt
			return after, after > before
		})
	}
	heartbeat(options.session)
	heartbeat(options.sender)
	if now := p.clock(t).Now; !now.Equal(start) {
		t.Fatalf("the probe's clock moved from %s to %s with no move of its control", start, now)
	}

	p.controlDo(t, "/test/role", map[string]bool{"claim": false})
	var refusal listenerwire.RoleRefusal
	if status := s.call(t, http.MethodGet, "/v1/roles/"+options.role, nil, nil); status != http.StatusNotFound {
		t.Fatalf("GET /v1/roles/%s after the release answered %d, want 404", options.role, status)
	}
	heartbeat(options.session)
	if status := s.call(t, http.MethodGet, "/v1/roles/"+options.role, nil, &refusal); status != http.StatusNotFound {
		t.Fatalf("GET /v1/roles/%s after a heartbeat that followed the release answered %d, want 404: the probe claimed it again", options.role, status)
	}
	p.controlDo(t, "/test/role", map[string]bool{"claim": true})
	if status := s.call(t, http.MethodGet, "/v1/roles/"+options.role, nil, &holder); status != http.StatusOK || holder.Holder != options.session {
		t.Fatalf("GET /v1/roles/%s after the claim answered %d %+v, want its holder %s", options.role, status, holder, options.session)
	}
}

// A probe whose role claim the listener lost claims the role again, as a session plugin does: a
// registration renews a claim the listener still holds but makes none, so the probe reads its
// claim back at each heartbeat and claims again at once when the listener holds no claim of its
// session and client instance. The test frees the claim at the listener itself, as the probe's
// session and client instance, the call the probe's own release makes, and not through the
// probe's control, so the probe still wants the role. The build's heartbeat is a second, so the
// probe can claim again between the release and the read that confirms it: the release is made
// again until a read finds the role unclaimed. Once the probe holds the role again, its next role
// message, sent one interval on through its control, is received.
func TestAProbeWhoseRoleClaimTheListenerLostClaimsItAgain(t *testing.T) {
	t.Parallel()
	s := startStack(t, "probe-claim-lost")
	options := s.probeOn(t, probeBinary(t, true, "github.com/cybermonklabs/legion/packages/envoy/cmd/envoy-probe/probe.heartbeatBuild=1s"), "ses_probe_claim_lost", true)
	p := startProbe(t, options)
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	start := p.clock(t).Now
	lookup := "/v1/roles/" + options.role

	var holder listenerwire.RoleHolder
	if status := s.call(t, http.MethodGet, lookup, nil, &holder); status != http.StatusOK || holder.Holder != options.session || holder.ClientInstanceID == "" {
		t.Fatalf("GET %s answered %d %+v, want its holder %s with a client instance", lookup, status, holder, options.session)
	}
	release := listenerwire.UnsubscribeRequest{SessionID: options.session, Topics: []string{"notifications.role." + options.role}, ClientInstanceID: holder.ClientInstanceID}
	testwait.Until(t, "GET "+lookup+" to answer 404 once the test released the claim at the listener", func() (int, bool) {
		if status := s.call(t, http.MethodPost, "/v1/interests/unsubscribe", release, nil); status != http.StatusOK {
			t.Fatalf("the release of %s as %s's client instance %s answered %d", options.role, options.session, holder.ClientInstanceID, status)
		}
		status := s.call(t, http.MethodGet, lookup, nil, nil)
		return status, status == http.StatusNotFound
	})
	testwait.Until(t, "GET "+lookup+" to answer the probe's session as its holder again", func() (listenerwire.RoleHolder, bool) {
		p.requireRunning(t)
		var again listenerwire.RoleHolder
		status := s.call(t, http.MethodGet, lookup, nil, &again)
		return again, status == http.StatusOK && again.Holder == options.session && again.ClientInstanceID == holder.ClientInstanceID
	})

	p.step(t, start.Add(probe.DefaultInterval))
	p.await(t, "the receipt of role 1 once it holds the role again", received(probe.PathRole, 1))
}

// A probe whose first registrations the listener refuses, as a listener whose /v1 gate is still
// closed answers 503 service starting while its pod starts beside the probe's, registers again
// soon enough that its first messages are received before the receipt bound. A session plugin
// makes one more registration 20 to 40 s after a failed one (envoy-client's
// heartbeatRetryDelayMs), not a whole heartbeat later. A probe that waits for its next 90-second
// heartbeat holds no role claim until then, so the listener keeps its first role messages and
// delivers them only at that claim, more than 60 s after their sends: the probe counts them
// overdue, and envoy_probe_delivery_overdue fires though the listener delivered at once. The probe
// runs with its production interval (15 s) and receipt bound (60 s); a gate in front of the
// listener refuses the first registration of each session and forwards everything else.
func TestAProbeWhoseFirstRegistrationIsRefusedCountsNoMessageOverdue(t *testing.T) {
	t.Parallel()
	s := startStack(t, "probe-refused-first")
	target, err := url.Parse(s.listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	var mu sync.Mutex
	refused := 0
	gate := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/interests/subscribe" {
			mu.Lock()
			refuse := refused < 2
			if refuse {
				refused++
			}
			mu.Unlock()
			if refuse {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":"service starting"}`)
				return
			}
		}
		forward.ServeHTTP(w, r)
	})
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: gate, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	options := s.probeOn(t, probeBinary(t, true), "ses_probe_refused_first", true)
	options.listenerURL = "http://" + listener.Addr().String()
	p := startProbe(t, options)
	start := p.clock(t).Now
	retries := p.armedBetween(t, "the retries of both refused registrations", start.Add(probe.DefaultInterval), start.Add(probe.DefaultReceiptBound), 2)
	p.step(t, start.Add(probe.DefaultInterval))
	for _, at := range retries {
		p.step(t, at)
	}
	line := p.await(t, "the receipt of role 1", received(probe.PathRole, 1))
	mu.Lock()
	refusals := refused
	mu.Unlock()
	if refusals != 2 {
		t.Fatalf("the gate refused %d registrations, want the first of each of the probe's two sessions", refusals)
	}
	var after time.Duration
	if line.Seconds != nil {
		after = time.Duration(*line.Seconds * float64(time.Second))
	}
	if line.Overdue || line.Seconds == nil || after >= probe.DefaultReceiptBound {
		t.Fatalf("the probe received its first role message %s after its send, overdue %t, want it before the %s receipt bound: it registered again only at its next heartbeat after its first registrations were refused, where a session plugin registers again 20 to 40 s after a failed registration",
			after, line.Overdue, probe.DefaultReceiptBound)
	}
	body := p.scrape(t)
	for _, path := range []string{probe.PathDirect, probe.PathRole} {
		require(t, body, series(probe.OverdueTotalMetric, path), 0)
	}
}

// A probe whose first role claim the listener refuses, once both its sessions' registrations
// landed, claims again soon enough that its first role message is received before the receipt
// bound. A session plugin claims again at its retry, 20 to 40 s after a claim that did not land,
// as it registers again after a registration that did not. A probe that claims again only at its
// next 90-second heartbeat holds no role claim until then, so the listener keeps its first role
// messages and delivers them only at that claim, more than 60 s after their sends: the probe
// counts them overdue, and envoy_probe_delivery_overdue fires though the listener delivered at
// once. The probe runs with its production interval (15 s) and receipt bound (60 s); a gate in
// front of the listener refuses the probe's first role claim and forwards everything else.
func TestAProbeWhoseFirstRoleClaimIsRefusedCountsNoMessageOverdue(t *testing.T) {
	t.Parallel()
	s := startStack(t, "probe-refused-claim")
	target, err := url.Parse(s.listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	var mu sync.Mutex
	refused := 0
	gate := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/roles/set" {
			mu.Lock()
			refuse := refused < 1
			if refuse {
				refused++
			}
			mu.Unlock()
			if refuse {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":"service starting"}`)
				return
			}
		}
		forward.ServeHTTP(w, r)
	})
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: gate, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	options := s.probeOn(t, probeBinary(t, true), "ses_probe_refused_claim", true)
	options.listenerURL = "http://" + listener.Addr().String()
	p := startProbe(t, options)
	start := p.clock(t).Now
	retries := p.armedBetween(t, "the retry of the refused claim", start.Add(probe.DefaultInterval), start.Add(probe.DefaultReceiptBound), 1)
	p.step(t, start.Add(probe.DefaultInterval))
	p.step(t, retries[0])
	line := p.await(t, "the receipt of role 1", received(probe.PathRole, 1))
	mu.Lock()
	refusals := refused
	mu.Unlock()
	if refusals != 1 {
		t.Fatalf("the gate refused %d role claims, want the first", refusals)
	}
	var after time.Duration
	if line.Seconds != nil {
		after = time.Duration(*line.Seconds * float64(time.Second))
	}
	if line.Overdue || line.Seconds == nil || after >= probe.DefaultReceiptBound {
		t.Fatalf("the probe received its first role message %s after its send, overdue %t, want it before the %s receipt bound: it claimed again only at its next heartbeat after its first claim was refused, where a session plugin claims again 20 to 40 s after a failed claim",
			after, line.Overdue, probe.DefaultReceiptBound)
	}
	body := p.scrape(t)
	for _, path := range []string{probe.PathDirect, probe.PathRole} {
		require(t, body, series(probe.OverdueTotalMetric, path), 0)
	}
}

// The probe sends each path once every interval, 15 s when its settings name none, on its own
// clock: nothing before the first interval has passed, both paths at it, nothing again until the
// next, and each accepted send moves the path's last send to its moment. Each message arrives.
// Each count of sends follows the exact send lines of the interval it reads, and a send made
// between two intervals would take the next number, so the second interval's sends, numbered 2
// and made at 30 s, show that none came at 29 s.
func TestTheProbeSendsEachPathEveryInterval(t *testing.T) {
	t.Parallel()
	s := startStack(t, "probe-interval")
	p := startProbe(t, s.probeOn(t, probeBinary(t, true), "ses_probe_interval", true))
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	clock := p.clock(t)
	start := clock.Now
	first := start.Add(probe.DefaultInterval)
	clock = testwait.Until(t, "the probe's first send to be armed at "+first.Format(time.RFC3339), func() (controlClock, bool) {
		p.requireRunning(t)
		current := p.clock(t)
		return current, slices.ContainsFunc(current.Armed, first.Equal)
	})
	if len(clock.Armed) == 0 || slices.ContainsFunc(clock.Armed, func(at time.Time) bool { return !at.After(start) }) || !slices.ContainsFunc(clock.Armed, first.Equal) {
		t.Fatalf("before its first interval the probe's clock holds %v at %s, want its first send armed at %s and nothing due", clock.Armed, start, first)
	}
	isSend := func(l probeLine) bool { return l.Event == "send" }

	interval := func(n int, at time.Time) {
		t.Helper()
		for _, path := range []string{probe.PathDirect, probe.PathRole} {
			line := p.await(t, "its send "+path, sent(path, n))
			if line.Result != probe.ResultAccepted || line.SentAt == nil || !line.SentAt.Equal(at) {
				t.Fatalf("send %d of %s is %+v, want accepted at %s", n, path, line, at)
			}
			p.await(t, "the receipt of "+path, received(path, n))
		}
		if sends := p.matching(isSend); len(sends) != 2*n {
			t.Fatalf("by %s the probe made %d sends, want %d: %+v", at, len(sends), 2*n, sends)
		}
		body := p.scrape(t)
		require(t, body, series(probe.LastSendMetric, probe.PathDirect), unix(at))
		require(t, body, series(probe.LastSendMetric, probe.PathRole), unix(at))
	}

	p.step(t, first)
	interval(1, first)
	if status, raw := p.controlCall(t, http.MethodPost, "/test/clock", map[string]time.Time{"set": start.Add(29 * time.Second)}); status != http.StatusOK {
		t.Fatalf("set the probe's clock: %d %s", status, raw)
	}
	second := start.Add(2 * probe.DefaultInterval)
	p.step(t, second)
	interval(2, second)
}

// The probe sends each message as its sender, a session of its own: the role message reaches the
// session that holds the role, and each receipt names the sender as the envelope's source. A role
// message its holder itself sends is an echo the listener delivers to no one: the control is the
// test's own role message from the holder, which never reaches the probe, while the marker the
// test sends after it as the sender does.
func TestTheProbeSendsAsItsSenderSessionNotItsHolder(t *testing.T) {
	t.Parallel()
	s := startStack(t, "probe-sender")
	options := s.probeOn(t, probeBinary(t, true), "ses_probe_sender_rule", true)
	p := startProbe(t, options)
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	p.step(t, p.clock(t).Now.Add(probe.DefaultInterval))
	for _, path := range []string{probe.PathDirect, probe.PathRole} {
		if line := p.await(t, "the receipt of "+path, received(path, 1)); line.SourceSession != options.sender {
			t.Fatalf("the %s receipt names %q as its source, want the sender %s", path, line.SourceSession, options.sender)
		}
	}

	topic := "notifications.role." + options.role
	for _, from := range []string{options.session, options.sender} {
		if status := s.call(t, http.MethodPost, "/v1/messages/publish", listenerwire.PublishRequest{
			MessageBody: listenerwire.MessageBody{SourceSession: from, Message: "a role message the test sends as " + from, IdempotencyKey: id.New()},
			Topic:       topic,
		}, nil); status/100 != 2 {
			t.Fatalf("the role message from %s was answered %d", from, status)
		}
	}
	p.await(t, "the marker the test sent as the sender", func(l probeLine) bool {
		return l.Event == "foreign" && l.Topic == topic && l.SourceSession == options.sender
	})
	if echoes := p.matching(func(l probeLine) bool { return l.Event == "foreign" && l.SourceSession == options.session }); len(echoes) != 0 {
		t.Fatalf("the probe received its holder's own role message: %+v", echoes)
	}
}

// The probe registers and receives on the listener and the hub its settings name, and on no
// other: of two independent stacks, each a hub and a listener, the one it names holds both its
// sessions, its role claim and its NATS connection, and receives both paths; the other, the
// control, knows neither session, no claim of its role, and no connection of the probe's.
func TestTheProbeReceivesBothPathsThroughAListenerProcess(t *testing.T) {
	t.Parallel()
	named, other := startStack(t, "probe-target-named"), startStack(t, "probe-target-other")
	options := named.probeOn(t, probeBinary(t, true), "ses_probe_target", true)
	p := startProbe(t, options)
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	p.step(t, p.clock(t).Now.Add(probe.DefaultInterval))
	for _, path := range []string{probe.PathDirect, probe.PathRole} {
		p.await(t, "the receipt of "+path, received(path, 1))
	}

	for _, session := range []string{options.session, options.sender} {
		if status := named.call(t, http.MethodGet, "/v1/registry/"+session+"?view=registration", nil, nil); status != http.StatusOK {
			t.Errorf("the named listener answered %d for %s, want its registration", status, session)
		}
		if status := other.call(t, http.MethodGet, "/v1/registry/"+session+"?view=registration", nil, nil); status != http.StatusNotFound {
			t.Errorf("the other listener answered %d for %s, want 404", status, session)
		}
	}
	if status := named.call(t, http.MethodGet, "/v1/roles/"+options.role, nil, nil); status != http.StatusOK {
		t.Errorf("the named listener answered %d for the role, want its holder", status)
	}
	if status := other.call(t, http.MethodGet, "/v1/roles/"+options.role, nil, nil); status != http.StatusNotFound {
		t.Errorf("the other listener answered %d for the role, want 404", status)
	}
	probeConnections := func(server *testnats.Server) int {
		n := 0
		for _, connection := range server.Connections(t) {
			if connection.Stop == nil && strings.HasPrefix(connection.Name, "envoy-probe") {
				n++
			}
		}
		return n
	}
	if n := probeConnections(named.server); n != 1 {
		t.Errorf("the named hub holds %d open connections of the probe, want 1", n)
	}
	if n := probeConnections(other.server); n != 0 {
		t.Errorf("the other hub holds %d open connections of the probe, want none", n)
	}
}

// With no token file, the probe presents a broker session credential for each of its sessions,
// each traded under a key of its own (cipherclient): the session's connection to a hub whose
// clients the auth service admits (natscallout, introspecting the trade broker's tokens) is
// admitted as that session, the listener, taking broker tokens from the same broker beside its
// bearer, admits each session's own token for its registrations, its claim and the sender's
// sends, and both paths arrive. The probe's environment names an nkey seed that is no seed, which
// a probe that read the environment's NATS credential would refuse at its dial.
func TestTheProbeRegistersAndReceivesWithABrokerSessionCredential(t *testing.T) {
	t.Parallel()
	const machine = "probe-broker"
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	keys := testnats.NewCalloutKeys(t)
	listenerSeed, listenerKey := testnats.User(t)
	adminSeed, adminKey := testnats.User(t)
	grant := natsgrant.Listener(machine)
	url := testnats.StartWithCallout(t, keys,
		testnats.StaticUser{NKey: listenerKey, Publish: grant.Publish, Subscribe: grant.Subscribe},
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
	)
	bustest.ProvisionURL(t, url, 1, bus.WithEnvironment(testnats.SeedOnly(adminSeed)))
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	var calloutMu sync.Mutex
	calloutSessions := map[string]bool{}
	introspect := func(ctx context.Context, raw string) (ciphertoken.Introspection, error) {
		answer, err := broker.Introspect(ctx, raw)
		calloutMu.Lock()
		defer calloutMu.Unlock()
		if answer.Active {
			calloutSessions[answer.Session] = true
		}
		return answer, err
	}
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{machine})
	if err != nil {
		t.Fatalf("build the protected-consumer inventory: %v", err)
	}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed),
		Protected: protected,
	}, natscallout.Deps{Introspect: introspect, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("start the auth service: %v", err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatalf("the auth service's readiness: %v", err)
	}
	token := id.New()
	listener := listenertest.Start(t, listenertest.Options{NATSURL: url, MachineID: machine, Token: token, PublicURL: true, Unprovisioned: true, Env: []string{
		bus.NkeySeedEnvVar + "=" + listenerSeed,
		"ENVOY_AGENT_SECRETS_URL=" + broker.Server.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + write("account-token", "the listener's own account token"),
	}})
	listener.WaitForOutput(t, listenerReady)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", listener.Output.String())
		}
	})

	const session, sender = "ses_probe_broker", "ses_probe_broker_sender"
	p := startProbe(t, probeOptions{
		binary: probeBinary(t, true), listenerURL: listener.URL, natsURL: url, session: session, sender: sender, role: "probe-broker", observed: true,
		env: []string{
			cipherclient.BrokerURLVar + "=" + broker.Server.URL,
			cipherclient.IdentityVar + "=" + cipherclient.IdentityKubernetes,
			cipherclient.MachineTokenFileVar + "=" + write("pod-token", "pod-token"),
			bus.NkeySeedEnvVar + "=not a seed",
		},
	})
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	p.step(t, p.clock(t).Now.Add(probe.DefaultInterval))
	for _, path := range []string{probe.PathDirect, probe.PathRole} {
		if line := p.await(t, "the receipt of "+path, received(path, 1)); line.SourceSession != sender {
			t.Fatalf("the %s receipt names %q as its source, want %s", path, line.SourceSession, sender)
		}
	}

	presented := map[string]bool{}
	for _, answer := range broker.Presented() {
		if answer.Active {
			presented[answer.Session] = true
		}
	}
	if !presented[session] || !presented[sender] {
		t.Fatalf("the listener was presented live broker tokens of %v, want both %s and %s", presented, session, sender)
	}
	calloutMu.Lock()
	defer calloutMu.Unlock()
	if !calloutSessions[session] || calloutSessions[sender] {
		t.Fatalf("the auth service admitted connections presenting live tokens of %v, want the session %s's alone: the sender holds no connection", calloutSessions, session)
	}
}

// A probe serves on /metrics exactly the series of its list: each # TYPE line of its /metrics is a
// line of testdata/served-series.txt, and each line of the file is one it serves, from its start,
// before any send. With -update the test writes the file from what it read.
func TestTheProbeServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	p := startProbe(t, probeOptions{
		binary: probeBinary(t, false), listenerURL: "http://" + testport.Refused(t), natsURL: testnats.URL(t),
		session: "ses_probe_series", sender: "ses_probe_series_sender", role: "probe-series", tokenFile: writeToken(t),
	})
	body := p.scrape(t)
	var served []string
	for line := range strings.Lines(body) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	if len(served) == 0 {
		t.Fatalf("/metrics answered no # TYPE line:\n%s", body)
	}
	if *update {
		if err := os.WriteFile(servedSeriesFile, []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", servedSeriesFile, err)
		}
		return
	}
	raw, err := os.ReadFile(servedSeriesFile)
	if err != nil {
		t.Fatalf("read %s (go test -run '^TestTheProbeServesEverySeriesOfItsList$' ./cmd/envoy-probe/ -update writes it): %v", servedSeriesFile, err)
	}
	var listed []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" {
			listed = append(listed, line)
		}
	}
	if !slices.Equal(listed, served) {
		t.Fatalf("the probe's /metrics differs from %s (go test -run '^TestTheProbeServesEverySeriesOfItsList$' ./cmd/envoy-probe/ -update writes it again):\nlisted:\n%s\nserved:\n%s",
			servedSeriesFile, strings.Join(listed, "\n"), strings.Join(served, "\n"))
	}
}

// A probe built with the maximum gauge's window at 10 s (-X
// github.com/cybermonklabs/legion/packages/envoy/internal/metrics.maxWindowBuild=10s) serves a receipt's time as its
// maximum for 10 s of its clock and 0 from then on. The control is a probe of the ordinary window,
// two minutes, beside it on the same listener, which still serves the same receipt's time at 10 s.
func TestTheMaxWindowTakesItsBuildValue(t *testing.T) {
	t.Parallel()
	s := startStack(t, "probe-max-window")
	short := startProbe(t, s.probeOn(t, probeBinary(t, true, "github.com/cybermonklabs/legion/packages/envoy/internal/metrics.maxWindowBuild=10s"), "ses_probe_window_short", true))
	ordinary := startProbe(t, s.probeOn(t, probeBinary(t, true), "ses_probe_window_ordinary", true))
	largest := series(probe.SendToReceiptMetric+"_max", probe.PathDirect)
	for _, row := range []struct {
		name  string
		p     *probeProcess
		after float64
	}{{"the 10 s window", short, 0}, {"the ordinary window", ordinary, 5}} {
		p := row.p
		p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
		p.controlDo(t, "/test/holds/next", map[string]string{"path": probe.PathDirect, "age": "5s"})
		start := p.clock(t).Now
		p.step(t, start.Add(probe.DefaultInterval))
		p.await(t, "the hold of its first direct message", held(probe.PathDirect, 1))
		observed := start.Add(probe.DefaultInterval + 5*time.Second)
		p.step(t, observed)
		if line := p.await(t, "the held receipt", received(probe.PathDirect, 1)); line.Seconds == nil || *line.Seconds != 5 {
			t.Fatalf("%s: the held receipt is %+v, want it 5 s after its send", row.name, line)
		}
		require(t, p.scrape(t), largest, 5)
		if status, raw := p.controlCall(t, http.MethodPost, "/test/clock", map[string]time.Time{"set": observed.Add(10*time.Second - time.Nanosecond)}); status != http.StatusOK {
			t.Fatalf("%s: set the clock: %d %s", row.name, status, raw)
		}
		require(t, p.scrape(t), largest, 5)
		if status, raw := p.controlCall(t, http.MethodPost, "/test/clock", map[string]time.Time{"set": observed.Add(10 * time.Second)}); status != http.StatusOK {
			t.Fatalf("%s: set the clock: %d %s", row.name, status, raw)
		}
		if got := sample(t, p.scrape(t), largest); got != row.after {
			t.Fatalf("%s: %s = %v 10 s after the receipt, want %v", row.name, largest, got, row.after)
		}
	}
}

// The observation build's control server binds a loopback address alone: a probe whose
// ENVOY_PROBE_CONTROL_ADDR names the unspecified address, an address of another machine or a host
// name refuses to start, exit 2, naming the setting, and serves nothing. The control is a loopback
// address, where it serves its control.
func TestTheControlAddressIsLoopbackOnly(t *testing.T) {
	t.Parallel()
	binary := probeBinary(t, true)
	base := probeOptions{
		binary: binary, listenerURL: "http://" + testport.Refused(t), natsURL: testnats.URL(t),
		session: "ses_probe_control", sender: "ses_probe_control_sender", role: "probe-control", tokenFile: writeToken(t),
	}
	for _, addr := range []string{"0.0.0.0:0", "192.0.2.1:0", "localhost:0"} {
		options := base
		options.env = []string{probe.ControlAddrSetting + "=" + addr}
		cmd := exec.Command(binary)
		cmd.Env = probeEnvironment(options)
		refused := cmdtest.Start(t, "the probe with its control at "+addr, cmd)
		refused.WaitExit(t, "its refusal of "+addr)
		output := refused.Output.String()
		if code := refused.Cmd.ProcessState.ExitCode(); code != exitRefused || !strings.Contains(output, probe.ControlAddrSetting) || !strings.Contains(output, "loopback") || strings.Contains(output, `"event":"listening"`) {
			t.Errorf("the probe with its control at %s exited %d and wrote:\n%s\nwant exit %d naming %s and no listening line", addr, code, output, exitRefused, probe.ControlAddrSetting)
		}
	}
	base.observed = true
	served := startProbe(t, base)
	host, _, err := net.SplitHostPort(strings.TrimPrefix(served.control, "http://"))
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		t.Fatalf("the probe serves its control at %s, want a loopback address", served.control)
	}
	served.clock(t)
}

// The normal build serves no control: /test/clock is no route of its metrics server, and it
// writes no control line.
func TestTheNormalProbeHasNoTestClockRoute(t *testing.T) {
	t.Parallel()
	p := startProbe(t, probeOptions{
		binary: probeBinary(t, false), listenerURL: "http://" + testport.Refused(t), natsURL: testnats.URL(t),
		session: "ses_probe_normal", sender: "ses_probe_normal_sender", role: "probe-normal", tokenFile: writeToken(t),
	})
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		request, err := http.NewRequestWithContext(testwait.Context(t), method, p.metrics+"/test/clock", strings.NewReader(`{"advance":"15s"}`))
		if err != nil {
			t.Fatal(err)
		}
		response, err := p.client.Do(request)
		if err != nil {
			t.Fatalf("%s /test/clock: %v", method, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s /test/clock on the normal probe answered %d, want no route", method, response.StatusCode)
		}
	}
	p.scrape(t)
	if lines := p.matching(func(l probeLine) bool { return l.Server == "control" }); len(lines) != 0 {
		t.Fatalf("the normal probe names a control server: %+v", lines)
	}
}

// The normal build refuses ENVOY_PROBE_CONTROL_ADDR at its start, exit 2, naming the setting and
// the observation build that takes it, and serves nothing.
func TestTheNormalProbeRefusesTheControlSetting(t *testing.T) {
	t.Parallel()
	options := probeOptions{
		binary: probeBinary(t, false), listenerURL: "http://" + testport.Refused(t), natsURL: testnats.URL(t),
		session: "ses_probe_refuses", sender: "ses_probe_refuses_sender", role: "probe-refuses", tokenFile: writeToken(t),
		env: []string{probe.ControlAddrSetting + "=" + testport.LoopbackIP().String() + ":0"},
	}
	cmd := exec.Command(options.binary)
	cmd.Env = probeEnvironment(options)
	refused := cmdtest.Start(t, "the normal probe with a control address", cmd)
	refused.WaitExit(t, "its refusal of the control setting")
	output := refused.Output.String()
	if code := refused.Cmd.ProcessState.ExitCode(); code != exitRefused || !strings.Contains(output, probe.ControlAddrSetting) || !strings.Contains(output, observationTag) || strings.Contains(output, `"event":"listening"`) {
		t.Fatalf("the normal probe given %s exited %d and wrote:\n%s\nwant exit %d naming the setting and the observation build, and no listening line", probe.ControlAddrSetting, code, output, exitRefused)
	}
}

// Even an empty query or fragment delimiter changes where concatenated /v1 paths go. Refuse
// those URLs before the process serves or dials, naming only the setting, never its userinfo.
func TestTheProbeRefusesListenerURLQueryAndFragmentDelimiters(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{"?", "?query=value", "#", "#fragment"} {
		t.Run(suffix, func(t *testing.T) {
			t.Parallel()
			password := id.New()
			listener := url.URL{Scheme: "http", Host: "listener.example", User: url.UserPassword("probe", password)}
			options := probeOptions{
				binary: probeBinary(t, false), listenerURL: listener.String() + suffix,
				natsURL: "nats://127.0.0.1:4222", session: "ses_probe_url", sender: "ses_probe_url_sender",
				role: "probe-url", tokenFile: writeToken(t),
			}
			cmd := exec.Command(options.binary)
			cmd.Env = probeEnvironment(options)
			refused := cmdtest.Start(t, "the probe with a query or fragment delimiter", cmd)
			refused.WaitExit(t, "its refusal of the listener URL")
			output := refused.Output.String()
			if code := refused.Cmd.ProcessState.ExitCode(); code != exitRefused || !strings.Contains(output, probe.ListenerURLSetting) ||
				strings.Contains(output, password) || strings.Contains(output, "listener.example") || strings.Contains(output, `"event":"listening"`) {
				t.Fatalf("the probe with delimiter %q exited %d and wrote:\n%s\nwant exit %d naming only %s, and no listening line", suffix, code, output, exitRefused, probe.ListenerURLSetting)
			}
		})
	}
}

func writeToken(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "listener-token")
	if err := os.WriteFile(path, []byte(id.New()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
