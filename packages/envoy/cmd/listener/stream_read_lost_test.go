package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARegistrationBehindAnotherSessionsLostStreamReadIsAnswered(t *testing.T) {
	t.Parallel()
	const (
		restarting  = "ses_restart_whose_stream_read_is_lost"
		registering = "ses_registers_behind_the_lost_read"
	)
	_, uri := testnats.StartOnMemoryFilesystem(t)
	client := setupPublishTestClientOn(t, uri)
	registry, sessions := setupSessionsTestOn(t, uri, nil, nil)
	relay := startSubjectStallRelay(t, uri)
	overlap := clocktest.New(time.Unix(0, 0))
	delivery, err := connectSessionDelivery([]string{relay.relayed}, bus.SessionConsumerInactiveThreshold, client, logging.NewWithWriter("test", io.Discard),
		heldClient(t, bus.WithStreamReadOverlapClock(overlap))...)
	if err != nil {
		t.Fatalf("open the session-consumer connection through the relay: %v", err)
	}
	t.Cleanup(delivery.close)
	delivery.relay = &recordingRelay{}
	mux := http.NewServeMux()
	registerV1Routes(mux, holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: delivery}), "test-machine", logging.NewWithWriter("test", io.Discard))

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	agent := []string{contracts.LegacyAgentSubject(restarting)}
	if _, err := delivery.consumers.Ensure(ctx, restarting, agent, 0); err != nil {
		t.Fatalf("create the restarting session's consumer: %v", err)
	}
	testwait.Eventually(t, "the warm-up stream read's overlap timer to stop", func() bool {
		return overlap.Arms() > 0 && len(overlap.Armed()) == 0
	})
	boundary := overlap.Now().Add(250 * time.Millisecond)
	relay.stallFirst(1, "$JS.API.STREAM.INFO."+bus.Stream)
	restarted := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the canceled restart to return", restarted)
	})
	go func() {
		defer close(restarted)
		_, _ = delivery.consumers.RestartAtFloor(ctx, restarting, agent)
	}()
	testwait.Next(t, "the relay to drop the restart's stream read", &relay.swallowed, func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.STREAM.INFO."+bus.Stream)
	})
	overlap.AwaitArmedAt(t, "the lost restart's stream-read overlap", boundary)

	body, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: registering, Topics: []string{contracts.LegacyAgentSubject(registering)}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"}})
	if err != nil {
		t.Fatalf("marshal the registration: %v", err)
	}
	answered := serveInBackground(mux, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(string(body))).WithContext(ctx))
	t.Cleanup(func() {
		cancel()
		if answered != nil {
			testwait.ReceiveInCleanup(t, "the canceled registration to return", answered)
		}
	})
	overlap.Set(boundary.Add(-time.Nanosecond))
	if armed := overlap.Armed(); !slices.Equal(armed, []time.Time{boundary}) {
		t.Fatalf("stream-read overlap timers = %v, want only %s one nanosecond before the overlap ends", armed, boundary)
	}
	select {
	case recorder := <-answered:
		answered = nil
		t.Fatalf("registration answered %d before the overlap clock reached 250 ms: %s", recorder.Code, recorder.Body.String())
	default:
	}
	select {
	case <-restarted:
		t.Fatal("the restart returned while its first stream read was still lost")
	default:
	}
	overlap.Set(boundary)
	recorder := testwait.Receive(t, "the registration to answer after the overlap clock reaches 250 ms", answered)
	answered = nil
	if recorder.Code != http.StatusOK {
		t.Fatalf("registration behind another session's lost stream read answered %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	select {
	case <-restarted:
		t.Fatal("the restart returned before the registration answered, although its first stream read was still lost")
	default:
	}
}
