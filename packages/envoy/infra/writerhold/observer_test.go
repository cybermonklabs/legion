package writerhold

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

type observerHost struct {
	Host
	observer *dialobserve.Observer
}

func (h observerHost) DialObserver() *dialobserve.Observer { return h.observer }

// The control is supplying observerHost instead of the production KubeHub: the
// same constructor then takes that case's observer, never another host's.
func TestRealDepsLeavesDialObserverNil(t *testing.T) {
	dir := t.TempDir()
	kube := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kube, []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: https://127.0.0.1:1\ncontexts:\n- name: local\n  context:\n    cluster: local\ncurrent-context: local\n"), 0600); err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(dir, "credentials.json")
	// Construction reads these inert credentials but makes no API request.
	if err := os.WriteFile(credentials, []byte(`{"type":"authorized_user","client_id":"unused","client_secret":"unused","refresh_token":"unused"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kube)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentials)
	d := RealDeps()
	op, err := d.Operator(t.Context(), HubFlags{})
	if err != nil {
		t.Fatal(err)
	}
	if op.observer != nil {
		t.Fatal("RealDeps enabled a dial observer")
	}
	observer := &dialobserve.Observer{}
	if NewOperator(HubFlags{}, observerHost{observer: observer}).observer != observer {
		t.Fatal("host capability did not reach its own operator")
	}
	if NewOperator(HubFlags{}, factsHost{}).observer != nil {
		t.Fatal("a different host acquired the observer")
	}
}

// Removing or changing any original option, or installing any observation option
// on the nil path, breaks these behavioral option assertions.
func TestUnobservedOperatorAndProbeOptionsStayUnchanged(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	options := nats.GetDefaultOptions()
	for _, option := range operatorOptions(file, "operator-name", 10*time.Second) {
		if err := option(&options); err != nil {
			t.Fatal(err)
		}
	}
	if options.Name != "operator-name" || options.InboxPrefix != natsgrant.OperatorInbox || options.Timeout != 10*time.Second || options.MaxReconnect != -1 || !options.AllowReconnect || !options.IgnoreAuthErrorAbort {
		t.Fatalf("operator options: %+v", options)
	}
	user, password := options.UserInfo()
	if user != natscred.ServiceUser || password != "first" {
		t.Fatal("operator credential changed")
	}
	if err := os.WriteFile(file, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	_, password = options.UserInfo()
	if password != "second" {
		t.Fatal("operator credential was not reread")
	}
	probe := nats.GetDefaultOptions()
	for _, option := range probeOptions("probe-token", ProbeTimeout) {
		if err := option(&probe); err != nil {
			t.Fatal(err)
		}
	}
	if probe.User != natscred.ServiceUser || probe.Password != "probe-token" || probe.Name != "envoy-infra hold probe" || probe.AllowReconnect || probe.Timeout != 10*time.Second {
		t.Fatalf("probe options: %+v", probe)
	}
	var observer *dialobserve.Observer
	for _, kind := range []dialobserve.DialKind{dialobserve.OperatorInitial, dialobserve.Probe} {
		dialer, added := observer.Options(kind, []string{"nats://127.0.0.1:4222"}, 10*time.Second)
		if dialer != nil || len(added) != 0 {
			t.Fatal("nil observer added options")
		}
	}
	for _, o := range []nats.Options{options, probe} {
		if o.CustomDialer != nil || o.AllowMultipathTCP != nil || o.DisconnectedErrCB != nil || o.ReconnectedCB != nil || o.ReconnectToServerCB != nil || o.SkipHostLookup || o.IgnoreDiscoveredServers {
			t.Fatal("unobserved dial or pool settings changed")
		}
	}
}

type observedTestResult struct {
	attempt dialobserve.Attempt
	result  dialobserve.Result
}

// This runs the real two dial sites against local nats-servers. Its controls are
// removing either dial hook, ending at a queued reconnect callback, ignoring the
// refused handshake, or giving the probe's observer the comma-joined URL list the
// held-row probe dials as one URL: each loses a required window or its exact
// server answer.
func TestDialObserverRecordsRealReconnectAndRefusedAuthorization(t *testing.T) {
	ctx := rowContext(t)
	// The accepted token is made at run time: the test needs a token the server admits, not a
	// particular one.
	accepted := strings.ReplaceAll(t.Name(), "/", "-")
	start := func() (*natsserver.Server, string) {
		opts := &natsserver.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
			Users: []*natsserver.User{{Username: natscred.ServiceUser, Password: accepted}}}
		srv, err := natsserver.NewServer(opts)
		if err != nil {
			t.Fatal(err)
		}
		go srv.Start()
		t.Cleanup(func() { srv.Shutdown(); srv.WaitForShutdown() })
		if !srv.ReadyForConnections(30 * time.Second) {
			t.Fatal("server did not start")
		}
		u, err := url.Parse(srv.ClientURL())
		if err != nil {
			t.Fatal(err)
		}
		return srv, u.Host
	}
	srv, host := start()
	other, otherHost := start()
	results := make(chan observedTestResult, 32)
	events := make(chan dialobserve.Event, 32)
	var mu sync.Mutex
	active := false
	observer := &dialobserve.Observer{Addresses: map[string]struct{}{host: {}, otherHost: {}}}
	observer.Start = func(a dialobserve.Attempt) func(dialobserve.Result) {
		mu.Lock()
		if active {
			t.Error("authorization windows overlapped")
		}
		active = true
		mu.Unlock()
		return func(r dialobserve.Result) {
			mu.Lock()
			active = false
			mu.Unlock()
			results <- observedTestResult{a, r}
		}
	}
	observer.Notify = func(e dialobserve.Event) { events <- e }
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(accepted), 0600); err != nil {
		t.Fatal(err)
	}
	op := NewOperator(HubFlags{NATS: []string{srv.ClientURL()}, TokenFile: file}, observerHost{observer: observer})
	nc, err := op.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	next := func() observedTestResult {
		select {
		case r := <-results:
			return r
		case <-ctx.Done():
			t.Fatal("missing authorization window")
			return observedTestResult{}
		}
	}
	initial := next()
	if initial.attempt.Kind != dialobserve.OperatorInitial || initial.result.Answer != dialobserve.AnswerPONG || initial.result.Error != "" {
		t.Fatalf("initial window: %+v", initial)
	}
	cid, err := nc.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.DisconnectClientByID(cid); err != nil {
		t.Fatal(err)
	}
	reconnected := next()
	if reconnected.attempt.Kind != dialobserve.OperatorReconnect || reconnected.attempt.Connection != initial.attempt.Connection || reconnected.result.Answer != dialobserve.AnswerPONG {
		t.Fatalf("reconnect window: %+v", reconnected)
	}
	// A later real CONNECT is refused. It remains a failed reconnect window even
	// though nats.go does not deliver ReconnectedCB for that handshake.
	if err := os.WriteFile(file, []byte("refused"), 0600); err != nil {
		t.Fatal(err)
	}
	disconnected := false
waitReconnect:
	for {
		select {
		case e := <-events:
			if e.Kind == dialobserve.EventDisconnect {
				disconnected = true
			}
			if e.Kind == dialobserve.EventReconnect {
				if !disconnected {
					t.Fatal("reconnect callback had no preceding disconnect")
				}
				break waitReconnect
			}
		case <-ctx.Done():
			t.Fatal("missing reconnect callback")
		}
	}
	cid, err = nc.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.DisconnectClientByID(cid); err != nil {
		t.Fatal(err)
	}
	refused := next()
	if refused.attempt.Kind != dialobserve.OperatorReconnect || refused.attempt.Connection != initial.attempt.Connection || refused.result.Answer != dialobserve.AnswerError || refused.result.Error == "" {
		t.Fatalf("refused reconnect: %+v", refused)
	}
	// Stop reconnects before exercising the probe; the observer is not a dial substitute.
	nc.Close()
	if _, err := op.Connect(ctx); !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("initial authorization result: %v", err)
	}
	for {
		failed := next()
		if failed.attempt.Kind != dialobserve.OperatorInitial {
			continue
		}
		if failed.result.Answer != dialobserve.AnswerError || failed.result.Error == "" || failed.attempt.Connection == initial.attempt.Connection {
			t.Fatalf("refused initial authorization: %+v", failed)
		}
		break
	}
	// The held-row probe dials the hub's client URLs joined by commas (probeRefused); each dial
	// of that list is a window of its own, at a declared address.
	if err := op.dialProbe(ctx, srv.ClientURL()+","+other.ClientURL(), "refused"); !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("probe result: %v", err)
	}
	for {
		probe := next()
		if probe.attempt.Kind != dialobserve.Probe {
			continue
		}
		if probe.attempt.Unattributed != "" || (probe.attempt.Address != host && probe.attempt.Address != otherHost) {
			t.Fatalf("unobserved probe dial: %+v", probe)
		}
		if probe.result.Answer != dialobserve.AnswerError || probe.result.Error == "" || probe.attempt.Connection == initial.attempt.Connection {
			t.Fatalf("refused probe: %+v", probe)
		}
		break
	}
}
