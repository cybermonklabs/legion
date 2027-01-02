package app

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/agenthost/abi"
)

func TestSessionComposition(t *testing.T) {
	var calls []string
	defer func() {
		want := []string{"inbound", "registrar", "delivery", "register", "socket", "serve", "flush", "end"}
		if !slices.Equal(calls, want) {
			t.Errorf("component calls = %q, want %q", calls, want)
		}
	}()
	inbound := &testInbound{started: make(chan struct{})}
	store := &testStore{flush: func() { calls = append(calls, "flush") }}
	registrar := &testRegistrar{
		register: func(ctx context.Context, registration abi.Registration) (abi.Answer, error) {
			select {
			case <-inbound.started:
			case <-ctx.Done():
				return abi.Answer{}, ctx.Err()
			}
			calls = append(calls, "register")
			if registration.SessionID != "session-1" {
				t.Errorf("registered session %q", registration.SessionID)
			}
			return abi.Answer{}, nil
		},
		end: func(ctx context.Context) {
			calls = append(calls, "end")
			if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
				t.Errorf("end needs a live context with a deadline, got %v", ctx)
			}
		},
	}
	sink := &testSink{}
	delivery := &testDelivery{started: make(chan struct{})}
	failed := errors.New("MCP reader failed")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	components := sessionComponents{
		inbound: func(_ context.Context, registration abi.Registration) (abi.Inbound, error) {
			calls = append(calls, "inbound")
			if registration.SessionID != "session-1" {
				t.Errorf("inbound opened session %q", registration.SessionID)
			}
			return inbound, nil
		},
		registrar: func(_ context.Context, got abi.Inbound, gotSink abi.Sink) (abi.Registrar, error) {
			calls = append(calls, "registrar")
			if got != inbound || gotSink != sink {
				t.Error("registrar did not receive the session's inbound and sink")
			}
			return registrar, nil
		},
		delivery: func(_ context.Context, got abi.Inbound, gotRegistrar abi.Registrar, gotSink abi.Sink, gotStore abi.Store) (deliveryRunner, error) {
			calls = append(calls, "delivery")
			if got != inbound || gotRegistrar != registrar || gotSink != sink || gotStore != store {
				t.Error("delivery did not receive the session's inbound, registrar, sink, and store")
			}
			return delivery, nil
		},
		socket: func(_ context.Context, path, sessionID string, got abi.Registrar, recent func(int) []abi.Message) error {
			calls = append(calls, "socket")
			if path != "terminal.sock" || sessionID != "session-1" || got != registrar {
				t.Error("socket did not receive the session path, identity, and registrar")
			}
			if messages := recent(1); len(messages) != 1 || messages[0].ID != "event-1" {
				t.Errorf("socket inbox = %+v", messages)
			}
			return nil
		},
		serve: func(ctx context.Context, path string) error {
			calls = append(calls, "serve")
			if path != "terminal.sock" {
				t.Errorf("tool server got socket %q", path)
			}
			select {
			case <-delivery.started:
			case <-ctx.Done():
				return ctx.Err()
			}
			cancel()
			return failed
		},
	}
	err := runSession(ctx, sessionConfig{
		registration: abi.Registration{SessionID: "session-1"}, socketPath: "terminal.sock", sink: sink, store: store,
	}, components)
	if !errors.Is(err, failed) {
		t.Fatalf("session = %v, want %v", err, failed)
	}
}

type testInbound struct {
	abi.Inbound
	started chan struct{}
}

func (in *testInbound) Run(ctx context.Context) error {
	close(in.started)
	<-ctx.Done()
	return ctx.Err()
}

type testRegistrar struct {
	abi.Registrar
	register func(context.Context, abi.Registration) (abi.Answer, error)
	end      func(context.Context)
}

func (r *testRegistrar) Register(ctx context.Context, registration abi.Registration) (abi.Answer, error) {
	return r.register(ctx, registration)
}

func (r *testRegistrar) End(ctx context.Context) error {
	r.end(ctx)
	return nil
}

type testSink struct{ abi.Sink }

type testStore struct {
	abi.Store
	flush func()
}

func (s *testStore) FlushState(context.Context) error {
	s.flush()
	return nil
}

type testDelivery struct{ started chan struct{} }

func (d *testDelivery) Run(ctx context.Context) error {
	close(d.started)
	<-ctx.Done()
	return ctx.Err()
}

func (*testDelivery) Recent(int) []abi.Message { return []abi.Message{{ID: "event-1"}} }
