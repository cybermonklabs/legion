package app

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/hosts/omp"
	"github.com/sjawhar/envoy/agenthost/transport"
	"github.com/sjawhar/envoy/agentsession"
)

type ohMyPiParts struct {
	mu           sync.Mutex
	host         agentsession.Harness
	asked        abi.Registration
	seen         []string
	sink         abi.Sink
	registered   []abi.Registration
	socketUp     chan struct{}
	ended        chan struct{}
	registration error
}

func newOhMyPiParts() *ohMyPiParts {
	return &ohMyPiParts{socketUp: make(chan struct{}), ended: make(chan struct{})}
}

func (p *ohMyPiParts) build(_ context.Context, host agentsession.Harness, registration abi.Registration, seen []string, sink abi.Sink) (sessionConfig, sessionComponents, error) {
	p.mu.Lock()
	p.host, p.asked, p.seen, p.sink = host, registration, seen, sink
	p.mu.Unlock()
	registration.Plugin = "pi-envoy"
	registrar := &testRegistrar{
		register: func(_ context.Context, r abi.Registration) (abi.Answer, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.registered = append(p.registered, r)
			return abi.Answer{}, p.registration
		},
		end:      func(context.Context) { close(p.ended) },
		describe: func(context.Context) (abi.SessionView, error) { return abi.SessionView{}, nil },
	}
	return sessionConfig{registration: registration, socketPath: "/run/envoy/s1.sock", sink: sink, store: &testStore{flush: func() {}}},
		sessionComponents{
			inbound: func(context.Context, transport.Config) (selectedInbound, error) {
				return selectedInbound{Inbound: &testInbound{started: make(chan struct{})}, status: func() transport.Status { return transport.Status{} }}, nil
			},
			registrar: func(context.Context, abi.Inbound, abi.Sink) (abi.Registrar, error) { return registrar, nil },
			delivery: func(context.Context, abi.Inbound, abi.Registrar, abi.Sink, abi.Store) (deliveryRunner, error) {
				return &testDelivery{started: make(chan struct{})}, nil
			},
			socket: func(context.Context, string, string, abi.Registrar, func(int) []abi.Message) error {
				close(p.socketUp)
				return nil
			},
		}, nil
}

func (p *ohMyPiParts) registrations() []abi.Registration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.registered)
}

func TestAnOhMyPiSessionRegistersRebindsAndEndsWithItsContext(t *testing.T) {
	parts := newOhMyPiParts()
	sink := &testSink{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session, err := openOhMyPiSession(ctx, omp.Spec{
		SessionID: "s1", Dir: "/work/a", Title: "first", SeenEventIDs: []string{"m0"}, Capabilities: []string{"modes"},
	}, sink, parts.build, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if session.SocketPath != "/run/envoy/s1.sock" {
		t.Fatalf("the session answered socket %q", session.SocketPath)
	}
	select {
	case <-parts.socketUp:
	default:
		t.Fatal("the session opened before its local socket was up")
	}
	if parts.host != agentsession.OhMyPi || parts.asked.SessionID != "s1" || parts.asked.Dir != "/work/a" || parts.asked.Title != "first" ||
		!slices.Equal(parts.asked.Capabilities, []string{"modes"}) || !slices.Equal(parts.seen, []string{"m0"}) || parts.sink != sink {
		t.Fatalf("the builder got host %q, registration %+v, seen %v", parts.host, parts.asked, parts.seen)
	}
	first := parts.registrations()
	if len(first) != 1 || first[0].Plugin != "pi-envoy" || first[0].Dir != "/work/a" {
		t.Fatalf("the session registered %+v", first)
	}

	if err := session.Rebind(ctx, omp.Spec{SessionID: "s1", Dir: "/work/b", Title: "second", Capabilities: []string{"modes", "shell"}}); err != nil {
		t.Fatal(err)
	}
	again := parts.registrations()
	if len(again) != 2 {
		t.Fatalf("a rebind registered %d times in all, want 2", len(again))
	}
	if got := again[1]; got.SessionID != "s1" || got.Dir != "/work/b" || got.Title != "second" || !slices.Equal(got.Capabilities, []string{"modes", "shell"}) || got.Plugin != "pi-envoy" {
		t.Fatalf("the rebind registered %+v", got)
	}

	cancel()
	select {
	case <-session.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not end with its context")
	}
	select {
	case <-parts.ended:
	default:
		t.Fatal("the session ended without ending its registration")
	}
}

func TestAnOhMyPiSessionThatCannotRegisterDoesNotOpen(t *testing.T) {
	parts := newOhMyPiParts()
	parts.registration = errors.New("the listener refused the session")
	_, err := openOhMyPiSession(t.Context(), omp.Spec{SessionID: "s1", Dir: "/work/a"}, &testSink{}, parts.build, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "the listener refused the session") {
		t.Fatalf("a session that could not register opened with %v", err)
	}
}
