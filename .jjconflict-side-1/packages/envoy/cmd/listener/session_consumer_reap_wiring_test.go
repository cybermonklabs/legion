package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTheSessionReaperAStartedListenerRunsDeletesTheReapedSessionsConsumer(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	binary := cmdtest.Build(t, "envoy-listener")
	listener := startListenerProcess(t, binary, uri, "session-consumer-reap-wiring",
		"ENVOY_SESSION_LIVE_WINDOW=100ms",
		"ENVOY_SESSION_GONE_HORIZON=700ms",
		"ENVOY_SESSION_REAP_INTERVAL=50ms",
		"ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL="+reapWiringSweepInterval(t).String(),
	)
	listener.waitHealthy(t)
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
	if err != nil {
		t.Fatalf("connect the test's view of the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)

	const sessionID = "ses_reap_wiring"
	status, body := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "e"))
	if status != http.StatusOK {
		t.Fatalf("register %s: status %d: %s", sessionID, status, body)
	}
	var answer subscribeAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the registration of %s: %v: %s", sessionID, err, body)
	}
	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer || answer.Delivery.ConsumerStart == 0 {
		t.Fatalf("the registration of %s did not report a consumer and its start: %s", sessionID, body)
	}

	listener.WaitForOutput(t, `"msg":"session reaper deleted the record of a session that reached the gone horizon with no clean stop"`)
	if output := listener.Output.String(); !strings.Contains(output, `"session_id":"`+sessionID+`"`) {
		t.Fatalf("the pass the listener ran names no record of %s:\n%s", sessionID, output)
	}
	if info, err := consumers.Info(t.Context(), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of %s is still on the stream after the pass deleted its record: %+v, %v; want the reaper the listener itself starts deleting it with the record",
			sessionID, info, err)
	}
}

func reapWiringSweepInterval(t *testing.T) time.Duration {
	t.Helper()
	now := time.Now()
	end, bounded := t.Deadline()
	if !bounded {
		end = now.Add(time.Hour)
	}
	seed := sweepPhaseSeed("session consumer sweep")
	for interval := time.Hour; interval <= 24*time.Hour; interval += time.Hour {
		if now.Add(untilPhase(now, interval, sweepPhase(seed, interval))).After(end) {
			return interval
		}
	}
	t.Fatal("could not schedule the consumer sweep after the test")
	return 0
}
