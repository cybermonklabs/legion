package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIWaitReturnsUnavailableWhenListenerStops(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "ci-wait-shutdown")
	listener.waitHealthy(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}

	const subject = "notifications.github.example.repo.pr.42.checks"
	const path = "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha=1234567890abcdef1234567890abcdef12345678&timeout=1m"
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, listenerOrigin(listener.port)+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	type answer struct {
		status int
		body   string
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		answered <- answer{status: response.StatusCode, body: string(body), err: err}
	}()
	consumer := testwait.Until(t, "the HTTP wait to have a pending JetStream pull", func() (string, bool) {
		select {
		case got := <-answered:
			t.Fatalf("HTTP wait answered before shutdown: %+v\n%s", got, listener.Output.String())
		default:
		}
		for info := range js.ConsumersInfo(bus.Stream, natsgo.Context(ctx)) {
			if info.Config.FilterSubject == subject && info.NumWaiting > 0 {
				return info.Name, true
			}
		}
		return "", false
	})

	listener.Terminate(t)
	got := testwait.Receive(t, "the pending HTTP response after SIGTERM", answered)
	listener.WaitExit(t, "SIGTERM")
	output := listener.Output.String()
	if got.err != nil || got.status != http.StatusServiceUnavailable || strings.TrimSpace(got.body) != `{"code":"listener_stopping","error":"check subscription unavailable"}` {
		t.Errorf("HTTP wait after SIGTERM returned %+v, want HTTP 503 listener_stopping with check subscription unavailable\n%s", got, output)
	}
	if strings.Contains(output, "http shutdown error") || !strings.Contains(output, "envoy-listener shutdown complete") {
		t.Errorf("listener did not finish HTTP shutdown within its grace period:\n%s", output)
	}
	if _, err := js.ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Errorf("JetStream consumer %s after shutdown: got %v, want consumer not found", consumer, err)
	}
}

func TestIsValidRole(t *testing.T) {
	t.Parallel()
	valid := []string{"legion-controller", "pi_dev", "r2d2", "a"}
	for _, role := range valid {
		if !roles.Valid(role) {
			t.Fatalf("expected role %q to be valid", role)
		}
	}

	invalid := []string{"", "Legion", "-bad", "bad.role", "bad role"}
	for _, role := range invalid {
		if roles.Valid(role) {
			t.Fatalf("expected role %q to be invalid", role)
		}
	}
}

func TestTopicPrefix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		topic string
		want  string
	}{
		{"notifications.github.acme.widgets.issue.42.comment", "notifications.github"},
		{"notifications.agent.ses_abc123", "notifications.agent"},
		{"notifications.slack.T01.C02.message", "notifications.slack"},
		{"single", "single"},
		{"", ""},
	}
	for _, tc := range cases {
		got := metrics.TopicPrefix(tc.topic)
		if got != tc.want {
			t.Errorf("TopicPrefix(%q) = %q, want %q", tc.topic, got, tc.want)
		}
	}
}

const listenerTestParallelism = 8
