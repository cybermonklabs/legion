package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type synchronizedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *synchronizedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func TestCommandServesHealthWhileAuthorityIsMissingAndStops(t *testing.T) {
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort(host, fmt.Sprint(ports[0]))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan int, 1)
	var stdout, stderr synchronizedBuffer
	go func() {
		done <- run(ctx, nil, []string{
			"ENVOY_ROLE_LISTEN_ADDR=" + address,
			"NATS_URLS=nats://127.0.0.1:4222",
			"NATS_SERVICE_TOKEN_FILE=/unavailable/token",
			"ENVOY_ROLE_PROJECT_ACCESS_MODE=named-only",
		}, &stdout, &stderr)
	}()
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: time.Second}
	defer client.CloseIdleConnections()
	testwait.Eventually(t, "the production command's health listener", func() bool {
		response, err := client.Get("http://" + address + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	for _, row := range []struct {
		path   string
		status int
	}{{"/readyz", 503}, {"/metrics", 200}} {
		response, err := client.Get("http://" + address + row.path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != row.status {
			t.Fatalf("%s = %d", row.path, response.StatusCode)
		}
	}
	cancel()
	if code := testwait.Receive(t, "the production command to stop", done); code != 0 {
		t.Fatalf("exit = %d", code)
	}
}

func TestCommandRefusesUnknownArgumentAndStaticCredential(t *testing.T) {
	for _, row := range []struct{ args, env []string }{
		{args: []string{"--setup"}},
		{args: []string{"unexpected"}},
		{env: []string{"NATS_URLS=nats://localhost:4222", "NATS_NKEY_SEED_FILE=/secret/seed"}},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), row.args, row.env, &stdout, &stderr); code != 2 {
			t.Fatalf("exit = %d, want 2", code)
		}
	}
}
