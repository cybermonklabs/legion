package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAnAcknowledgedSendIsObservedInTheSendHistogram(t *testing.T) {
	t.Parallel()
	if len(outboxSendBuckets) == 0 || outboxSendBuckets[0] != 0.001 {
		t.Fatalf("send histogram buckets = %v, want the first bound at 1ms", outboxSendBuckets)
	}
	for index, bound := range outboxSendBuckets {
		if index == 0 {
			continue
		}
		previous := outboxSendBuckets[index-1]
		if bound <= previous || (bound <= 0.05 && bound > previous*1.25+1e-12) {
			t.Fatalf("send histogram buckets %g -> %g are not increasing by at most 1.25 through 50ms", previous, bound)
		}
	}
	if !slices.Contains(outboxSendBuckets, 0.05) {
		t.Errorf("send histogram has no bound at 50ms: %v", outboxSendBuckets)
	}
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	ctx, cancel := context.WithCancel(t.Context())
	registry := metrics.New()
	state := &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, env: envGetter(nil), boot: bootConfig{MachineID: "histogram.example"}, met: registry,
		envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{url}}}}
	closeStream, closeNATS := state.connectMessageBus()
	t.Cleanup(func() {
		cancel()
		closeStream()
		closeNATS()
	})
	testwait.Until(t, "the outbox's reply path confirmed", func() (bool, bool) { return true, state.replyPath.Connected() })
	item := contracts.Envelope{
		EventID: "send-histogram-event", DedupeKey: "send-histogram-event", Source: "dispatch", SourceEventID: "1",
		Topic: contracts.LegacyDispatchIssueSubject("T-1", "message.created"), Payload: `{}`,
	}
	if err := testwait.Receive(t, "the reply path's acknowledged owner-topic send", state.replyPath.WindowUntil(nil).PublishAsync(item)); err != nil {
		t.Fatal(err)
	}
	scrape := func() string {
		t.Helper()
		response := httptest.NewRecorder()
		dispatchHandler(http.NewServeMux(), registry, nil, nil, clock.Deadline{}, natsHealth{}, nil, untouchedFiles{}, "", nil, nil, issuers{}, nil).
			ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET /metrics = %d: %s", response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	const sample = "envoy_dispatch_outbox_send_seconds_count 1"
	if body := scrape(); !slices.Contains(strings.Split(body, "\n"), sample) {
		t.Fatalf("startup's histogram did not observe the real acknowledgement:\n%s", body)
	}
	item.Topic = "notifications.dispatch.issue.invalid subject"
	if err := testwait.Receive(t, "the invalid subject refused before a send", state.replyPath.WindowUntil(nil).PublishAsync(item)); !errors.Is(err, bus.ErrRefused) {
		t.Fatalf("invalid subject = %v, want ErrRefused", err)
	}
	if body := scrape(); !slices.Contains(strings.Split(body, "\n"), sample) {
		t.Fatalf("the pre-send refusal changed the acknowledged-send count:\n%s", body)
	}
}
