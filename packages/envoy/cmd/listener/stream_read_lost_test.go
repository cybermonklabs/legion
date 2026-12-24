package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const registrationBehindALostStreamRead = time.Second

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the registration must answer in 1 s, 750 ms past its overlap bound.
func TestARegistrationBehindAnotherSessionsLostStreamReadIsAnswered(t *testing.T) {
	const (
		restarting  = "ses_restart_whose_stream_read_is_lost"
		registering = "ses_registers_behind_the_lost_read"
	)
	_, uri := testnats.StartOnMemoryFilesystem(t)
	client := setupPublishTestClientOn(t, uri)
	registry, sessions := setupSessionsTestOn(t, uri, nil, nil)
	relay := startSubjectStallRelay(t, uri)
	delivery, err := connectSessionDelivery([]string{relay.relayed}, bus.SessionConsumerInactiveThreshold, client, logging.NewWithWriter("test", io.Discard))
	if err != nil {
		t.Fatalf("open the session-consumer connection through the relay: %v", err)
	}
	t.Cleanup(delivery.close)
	delivery.relay = &recordingRelay{}
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: delivery}, "test-machine", logging.NewWithWriter("test", io.Discard))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent := []string{contracts.LegacyAgentSubject(restarting)}
	if _, err := delivery.consumers.Ensure(ctx, restarting, agent, 0); err != nil {
		t.Fatalf("create the restarting session's consumer: %v", err)
	}
	relay.stallFirst(1, "$JS.API.STREAM.INFO."+bus.Stream)
	restarted := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-restarted
	})
	go func() {
		defer close(restarted)
		_, _ = delivery.consumers.RestartAtFloor(ctx, restarting, agent, bus.SessionFence{})
	}()
	testwait.Next(t, "the relay to drop the restart's stream read", &relay.swallowed, func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.STREAM.INFO."+bus.Stream)
	})

	body, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: registering, Topics: []string{contracts.LegacyAgentSubject(registering)}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"}})
	if err != nil {
		t.Fatalf("marshal the registration: %v", err)
	}
	recorder := httptest.NewRecorder()
	started := time.Now()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(string(body))))
	took := time.Since(started)
	if recorder.Code != http.StatusOK || took > registrationBehindALostStreamRead {
		t.Fatalf("a registration behind another session's lost stream read answered %d in %s (body %s); want 200 within %s",
			recorder.Code, took.Round(time.Millisecond), recorder.Body.String(), registrationBehindALostStreamRead)
	}
}
