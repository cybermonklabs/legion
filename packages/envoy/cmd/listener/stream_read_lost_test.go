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
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A session's restart whose read of the notification stream's state is lost holds no other
// session's registration. Session A's restart at its ack floor (bus.SessionConsumers.RestartAtFloor,
// the call a relay restart makes) sends the stream info every session's consumer calls share, and
// the relay drops it on a connection that stays up. The connection's own bounds are held
// (heldClient), so nothing ends that read: it stays in flight for the whole row. Session B then
// registers for the first time: its consumer create joins the next read of the stream's state,
// which starts once A's has been out the overlap bound (sessionStreamReadOverlap in internal/bus),
// so B is answered 200 while A's read is still lost. Behind A's whole read B would never be
// answered. The overlap runs on a clocktest.Fake of the row's own
// (bus.WithStreamReadOverlapClock): the row waits until the lost read has armed it, moves it to its
// moment, and waits for B's answer, which it requires with A's restart still waiting. No span of
// the machine's clock decides it, and the route's own budget is held as well (holdRouteBounds).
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
	overlap := clocktest.New(time.Now())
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
	relay.stallFirst(1, "$JS.API.STREAM.INFO."+bus.Stream)
	restarted := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the lost stream read's restart to stop", restarted)
	})
	go func() {
		defer close(restarted)
		_, _ = delivery.consumers.RestartAtFloor(ctx, restarting, agent)
	}()
	testwait.Next(t, "the relay to drop the restart's stream read", &relay.swallowed, func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.STREAM.INFO."+bus.Stream)
	})

	body, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: registering, Topics: []string{contracts.LegacyAgentSubject(registering)}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"}})
	if err != nil {
		t.Fatalf("marshal the registration: %v", err)
	}
	// The restart's lost read armed the overlap when it started: the next read starts when the
	// clock reaches that moment, whether or not the registration has joined it yet.
	armed := overlap.AwaitArmed(t, "the overlap of the restart's lost stream read", 1)
	answered := serveInBackground(mux, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(string(body))))
	overlap.Set(armed[0])
	recorder := testwait.Receive(t, "the registration behind the lost stream read to answer", answered)
	select {
	case <-restarted:
		t.Fatal("the restart's lost stream read ended before the registration was answered, so the registration did not run behind it")
	default:
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("a registration behind another session's lost stream read answered %d (body %s), want 200 while that read is still lost",
			recorder.Code, recorder.Body.String())
	}
}
