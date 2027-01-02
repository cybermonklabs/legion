package main

import (
	"net"
	"testing"

	"github.com/sjawhar/envoy/internal/config"
)

func TestThermoOpsListenerConfigDefaultsToLoopback(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	t.Setenv("ENVOY_MACHINE_ID", "thermo-ops")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	t.Setenv("ENVOY_LISTEN_HOST", "")

	service, err := config.Load(0)
	if err != nil {
		t.Fatalf("load listener config: %v", err)
	}
	address := service.ListenAddress()
	if address != "127.0.0.1:0" {
		t.Fatalf("default listen address = %q, want 127.0.0.1:0", address)
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("bind default listener address: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	bound, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address type = %T, want *net.TCPAddr", listener.Addr())
	}
	if !bound.IP.IsLoopback() {
		t.Fatalf("default listener bound non-loopback address %s", bound.IP)
	}
}

func TestThermoOpsListenerConfigAllowsExplicitWidening(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	t.Setenv("ENVOY_MACHINE_ID", "thermo-ops")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	t.Setenv("ENVOY_LISTEN_HOST", "0.0.0.0")

	service, err := config.Load(9020)
	if err != nil {
		t.Fatalf("load listener config: %v", err)
	}
	if address := service.ListenAddress(); address != "0.0.0.0:9020" {
		t.Fatalf("explicit listen address = %q, want 0.0.0.0:9020", address)
	}
}
