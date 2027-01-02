package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/transport"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

func TestAgentHostSelectsRelay(t *testing.T) {
	attempt := make(chan string, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "DPoP ") || r.Header.Get("DPoP") == "" {
			t.Error("relay request lacks its signed session credential")
		}
		select {
		case attempt <- r.URL.Path:
		default:
		}
		http.Error(w, "fixture closes the upgrade", http.StatusServiceUnavailable)
	}))
	defer listener.Close()

	const session = "fixture-session"
	cfg := transport.Config{Session: session, Build: "fixture-build", Settings: envoysettings.Settings{URL: listener.URL}}
	fixture := listenerclienttest.NewBroker(t)
	subject, err := cipherclient.MachineIdentity(fixture.Lookup)
	if err != nil {
		t.Fatal(err)
	}
	key, err := cipherclient.MachineKey(fixture.Lookup)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Broker, err = cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(fixture.Lookup(cipherclient.BrokerURLVar)),
		Key:       key, Subject: subject, Session: session, Paths: transport.Paths(cfg),
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	unavailable := cfg
	unavailable.Settings.Inbound = "nats"
	unavailable.Settings.InboundSource = "ENVOY_INBOUND"
	if _, err := openSessionInbound(ctx, unavailable); err == nil || !strings.Contains(err.Error(), "does not carry") {
		t.Fatalf("unavailable inbound = %v", err)
	}
	if got := fixture.Sessions(); len(got) != 0 {
		t.Fatalf("unavailable inbound traded for %v", got)
	}

	inbound, err := openSessionInbound(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := inbound.status(); got != (transport.Status{Transport: transport.Relay, Build: "fixture-build"}) {
		t.Errorf("initial transport = %+v", got)
	}
	if got := fixture.Sessions(); !slices.Equal(got, []string{session}) {
		t.Errorf("broker traded for %v, want %q", got, session)
	}
	done := make(chan error, 1)
	go func() { done <- inbound.Run(ctx) }()
	select {
	case path := <-attempt:
		if want := "/v1/sessions/" + session + "/relay"; path != want {
			t.Errorf("relay request path = %q, want %q", path, want)
		}
	case <-ctx.Done():
		t.Error("relay request did not arrive")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("relay did not stop")
	}
}
