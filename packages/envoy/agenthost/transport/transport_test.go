package transport

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestSelectsConfiguredTransport(t *testing.T) {
	var r Registry
	r.Register(Relay, fakeFactory)
	r.Register(Today, fakeFactory)
	for _, tc := range []struct {
		setting string
		want    Kind
	}{
		{"listener", Relay},
		{"nats", Today},
		{"", Today},
	} {
		got, err := r.Select(Config{Settings: envoysettings.Settings{Inbound: tc.setting}}, nil)
		if got != tc.want || err != nil {
			t.Errorf("envoy.inbound %q selected %q, %v, want %q", tc.setting, got, err, tc.want)
		}
	}
}

func TestRefusesUnavailableTransportAtStart(t *testing.T) {
	var r Registry
	r.Register(Relay, fakeFactory)
	cfg := Config{Settings: envoysettings.Settings{Inbound: "nats", InboundSource: "ENVOY_INBOUND"}}
	if _, err := r.New(cfg, nil); err == nil || !strings.Contains(err.Error(), "ENVOY_INBOUND") || !strings.Contains(err.Error(), "build") {
		t.Fatalf("selecting NATS in a listener build gave %v", err)
	}
	cfg.Settings = envoysettings.Settings{}
	if got, err := r.Select(cfg, nil); err != nil || got != Relay {
		t.Fatalf("unconfigured listener build selected %q, %v", got, err)
	}
	cfg.Settings.Inbound, cfg.Settings.InboundSource = "off", "envoy.inbound"
	if _, err := r.New(cfg, nil); !errors.Is(err, ErrInboundOff) {
		t.Fatalf("envoy.inbound off gave %v", err)
	}
	cfg.Settings.Inbound = ""
	if _, err := r.New(cfg, nil); err == nil {
		t.Fatal("accepted an explicit empty envoy.inbound")
	}
}

func TestNativeRequiresAnAdmittedBuildAndBrokerPath(t *testing.T) {
	var r Registry
	r.Register(Relay, fakeFactory)
	r.Register(Today, fakeFactory)
	r.Register(Native, fakeFactory)
	caps := NativeCapabilities{
		DurableRecords: true, ConfirmsDurableWrites: true, RemovalRequestsAndReports: true,
		LibraryAdmitsAgents: true, LibrarySessionMailR7ToR11: true, LibraryRoleMail: true, TakesBackQueued: true,
	}
	cfg := Config{Native: caps, Settings: envoysettings.Settings{NativeNatsURLs: []string{"wss://native.example"}}}
	if got := r.Paths(cfg); !slices.Equal(got, []string{"legacy", "native"}) {
		t.Fatalf("configured eligible build requests %v", got)
	}
	allowed := nativeAnswer(t)
	blockedByList := *allowed
	blockedByList.PathProblem = "another_list"
	blockedByList.ListDiffers = "projects"
	for _, tc := range []struct {
		name   string
		answer *cipherclient.Token
		change func(*Config)
		want   Kind
	}{
		{"no token answer", nil, nil, Today},
		{"legacy answer", &cipherclient.Token{Path: "legacy"}, nil, Today},
		{"explicit legacy remains legacy despite a reason", &cipherclient.Token{Path: "legacy", PathProblem: "try_again"}, nil, Today},
		{"broker answer omits path", &cipherclient.Token{}, nil, Today},
		{"broker cannot name path", &cipherclient.Token{PathProblem: "try_again"}, nil, ""},
		{"named native", allowed, nil, Native},
		{"native list conflict stays on the native path", &blockedByList, nil, Native},
		{"native removal capability missing", allowed, func(c *Config) { c.Native.RemovalRequestsAndReports = false }, ""},
		{"native without authority", &cipherclient.Token{Path: "native"}, nil, ""},
		{"no native servers", allowed, func(c *Config) { c.Settings.NativeNatsURLs = nil }, ""},
		{"load generation build", allowed, func(c *Config) { c.Native.LibraryAdmitsAgents = false }, ""},
		{"incomplete session mail", allowed, func(c *Config) { c.Native.LibrarySessionMailR7ToR11 = false }, ""},
		{"missing role mail", allowed, func(c *Config) { c.Native.LibraryRoleMail = false }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := cfg
			if tc.change != nil {
				tc.change(&settings)
				if got := r.Paths(settings); !slices.Equal(got, []string{"legacy"}) {
					t.Fatalf("ineligible build requests %v", got)
				}
			}
			got, err := r.Select(settings, tc.answer)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("selected %q, %v, want %q", got, err, tc.want)
			}
		})
	}
	var listener Registry
	listener.Register(Relay, fakeFactory)
	if _, err := listener.New(cfg, allowed); err == nil || !strings.Contains(err.Error(), "build") {
		t.Fatalf("a native answer in the listener-only build gave %v", err)
	}
}

func TestSwitchMovesRunningSessionWithoutOverlappingDelivery(t *testing.T) {
	t.Parallel()
	var r Registry
	old, next, returned := makeFake(), makeFake(), makeFake()
	legacy := abi.Inbound(old)
	r.Register(Today, func(Config) (abi.Inbound, error) {
		open := legacy
		legacy = returned
		return open, nil
	})
	r.Register(Native, func(Config) (abi.Inbound, error) { return next, nil })
	cfg := Config{Build: "build-fixture", Settings: envoysettings.Settings{NativeNatsURLs: []string{"wss://native.example"}}, Native: NativeCapabilities{
		DurableRecords: true, ConfirmsDurableWrites: true, RemovalRequestsAndReports: true,
		LibraryAdmitsAgents: true, LibrarySessionMailR7ToR11: true, LibraryRoleMail: true, TakesBackQueued: true,
	}}
	inbound, err := r.New(cfg, &cipherclient.Token{Path: "legacy"})
	requireOK(t, err)
	const subject = "session.delivery"
	requireOK(t, inbound.Subscribe(subject))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- inbound.Run(ctx) }()
	waitSignal(t, ctx, old.started)
	if status := inbound.Status(); status.Transport != Today || status.Build != "build-fixture" || !status.Connected {
		t.Fatalf("start status = %+v", status)
	}
	old.frames <- abi.Frame{Subject: subject, Data: []byte("before")}
	output := inbound.Frames()
	if got := await(t, ctx, output); string(got.Data) != "before" {
		t.Fatalf("display before switch = %+v", got)
	}
	if err := inbound.Switch(ctx, &cipherclient.Token{PathProblem: "try_again"}); err == nil {
		t.Fatal("a pathless token with a problem switched the session")
	}
	if got := inbound.Status().Transport; got != Today {
		t.Fatalf("refused switch selected %q", got)
	}
	old.frames <- abi.Frame{Subject: subject, Data: []byte("after")}
	requireOK(t, inbound.Switch(ctx, nativeAnswer(t)))
	select {
	case <-old.stopped:
	default:
		t.Fatal("the old receiver was still running after the switch")
	}
	waitSignal(t, ctx, next.started)
	if got := await(t, ctx, next.subscriptions); got != subject {
		t.Fatalf("replacement subscribed to %q, want %q", got, subject)
	}
	if status := inbound.Status(); status.Transport != Native || status.Build != "build-fixture" || !status.Connected {
		t.Fatalf("switch status = %+v", status)
	}
	requireOK(t, inbound.Switch(ctx, &cipherclient.Token{}))
	if status := inbound.Status(); status.Transport != Native || !status.Connected {
		t.Fatalf("an unlabelled renewal cut a live native receiver: %+v", status)
	}
	next.frames <- abi.Frame{Subject: subject, Data: []byte("after")}
	next.frames <- abi.Frame{Subject: subject, Data: []byte("barrier")}
	for _, want := range []string{"after", "barrier"} {
		if got := await(t, ctx, output); string(got.Data) != want {
			t.Fatalf("display after switch = %q, want %q", got.Data, want)
		}
	}
	requireOK(t, inbound.Publish("receipt", []byte("received")))
	if got := await(t, ctx, next.published); got.Subject != "receipt" || string(got.Data) != "received" {
		t.Fatalf("publication after switch = %+v", got)
	}
	requireOK(t, inbound.Switch(ctx, &cipherclient.Token{Path: "legacy"}))
	waitSignal(t, ctx, next.stopped)
	waitSignal(t, ctx, returned.started)
	if status := inbound.Status(); status.Transport != Today || !status.Connected {
		t.Fatalf("explicit rollback status = %+v", status)
	}
	cancel()
	if err := await(t, t.Context(), finished); !errors.Is(err, context.Canceled) {
		t.Fatalf("controller ended with %v", err)
	}
}

type fixtureIdentity struct{}

func (fixtureIdentity) Token(context.Context) (string, string, error) {
	return "fixture-subject-token", "urn:ietf:params:oauth:token-type:jwt", nil
}

func (fixtureIdentity) Describe() string { return "selector fixture identity" }

func nativeAnswer(t *testing.T) *cipherclient.Token {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireOK(t, err)
	authority := native.TokenAnswer{Scope: "named", Projects: []string{"INFRA"}, Owner: "legion-infra", BindingGeneration: 1, OnBehalfOf: "person:fixture@example.com"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "fixture-native-token", "token_type": "DPoP", "expires_in": 3600,
			"envoy_path": "native", "authority": authority,
		}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(server.URL), Key: key, Subject: fixtureIdentity{},
		Session: "ses_selector_fixture", NoLauncherCredential: true, HTTP: server.Client(),
		Paths: []string{"legacy", "native"},
	})
	requireOK(t, err)
	answer, err := client.Token(t.Context())
	requireOK(t, err)
	return answer
}

func TestReceiverFailureEndsBlockedDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		receiver := &failingInbound{makeFake(), make(chan struct{})}
		var r Registry
		r.Register(Relay, func(Config) (abi.Inbound, error) { return receiver, nil })
		inbound, err := r.New(Config{}, nil)
		requireOK(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- inbound.Run(ctx) }()
		waitSignal(t, ctx, receiver.started)
		receiver.frames <- abi.Frame{Data: []byte("frame without a reader")}
		synctest.Wait()
		close(receiver.fail)
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, errReceiverFixture) {
				t.Fatalf("controller ended with %v", err)
			}
		default:
			t.Fatal("the receiver ended while the controller waited to deliver its pending frame")
		}
	})
}

var errReceiverFixture = errors.New("the receiver failed")

type failingInbound struct {
	*fakeInbound
	fail chan struct{}
}

func (f *failingInbound) Run(ctx context.Context) error {
	close(f.started)
	defer close(f.frames)
	defer close(f.stopped)
	select {
	case <-f.fail:
		return errReceiverFixture
	case <-ctx.Done():
		return ctx.Err()
	}
}

type fakeInbound struct {
	started, stopped  chan struct{}
	frames, published chan abi.Frame
	subscriptions     chan string
}

func makeFake() *fakeInbound {
	return &fakeInbound{make(chan struct{}), make(chan struct{}), make(chan abi.Frame, 4), make(chan abi.Frame, 4), make(chan string, 4)}
}

func fakeFactory(Config) (abi.Inbound, error) { return makeFake(), nil }

func (f *fakeInbound) Run(ctx context.Context) error {
	close(f.started)
	<-ctx.Done()
	close(f.stopped)
	close(f.frames)
	return ctx.Err()
}
func (f *fakeInbound) Subscribe(subject string) error { f.subscriptions <- subject; return nil }
func (f *fakeInbound) Publish(subject string, data []byte) error {
	f.published <- abi.Frame{Subject: subject, Data: data}
	return nil
}
func (f *fakeInbound) Frames() <-chan abi.Frame { return f.frames }
func (f *fakeInbound) Connected() bool {
	select {
	case <-f.stopped:
		return false
	case <-f.started:
		return true
	default:
		return false
	}
}
func (f *fakeInbound) Flush(ctx context.Context) error { return ctx.Err() }

func waitSignal(t *testing.T, ctx context.Context, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func await[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case item, ok := <-ch:
		if !ok {
			t.Fatal("unexpected closed channel")
		}
		return item
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
