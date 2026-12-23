package main

// The rig several of this package's tests share: a bus client of the test's own, the envelopes it
// publishes through it, the wait for a durable to have settled, the wait for a started listener
// to list a session as registered through a machine, the still clock a listener's routes run on,
// and a post sent again as a deployed client sends it again. They are here, in a file that tests
// nothing itself, because the tests that use them are spread across this package and no one of
// those files owns them.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// connectPublisher opens a bus client of the test's own, apart from the listener's: a publish
// through it reaches NATS as one from any session holding its own connection does, core NATS for a
// topic the stream does not store and JetStream for one it does (bus.Client.Publish). Its JetStream
// requests wait to the shared give-up (answeredRequests), and so does each publish
// (eventPublisherBounds).
func connectPublisher(t *testing.T, uri string) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{uri}, append([]bus.ConnectOption{bus.WithName("listener-test-publisher"), answeredRequests(t)}, eventPublisherBounds(t)...)...)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return client
}

// eventPublisherBounds are the options of a bus client that publishes a test's own events, which
// are the test's setup and not what it measures: each publish waits until the test's give-up
// (clocktest.TimeoutsAtGiveUp), not the bus's own 5 s bound on the wall clock (publishBound),
// which a loaded machine's answer can pass. Publish and a core publish arm that bound on the
// client's clock, a stored publish on the acknowledgement clock
// (docs/testing/a-product-bound-a-test-does-not-measure.md). The listener's own client never
// takes them: its bounds are what the tests measure.
func eventPublisherBounds(t *testing.T) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
	}
}

// newEnvelope is a valid envelope from source on topic carrying message, with ids of its own. Its
// dedupe key keeps the prefix it was written with: role_lane_test.go compares a role forward's
// dedupe key against that prefix, so the two are one choice.
func newEnvelope(source, topic, message string) contracts.Envelope {
	eventID := "evt-" + id.New()
	return contracts.Envelope{
		EventID:        eventID,
		Source:         source,
		SourceEventID:  eventID,
		Topic:          topic,
		DedupeKey:      "live-topics-test." + eventID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: message,
		Payload:        message,
		TraceID:        "trace-" + eventID,
	}
}

// publish publishes item through client and flushes, so the server holds it when publish returns.
func publish(t *testing.T, client *bus.Client, item contracts.Envelope) {
	t.Helper()
	if err := client.Publish(item); err != nil {
		t.Fatalf("publish %s: %v", item.Topic, err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publish of %s: %v", item.Topic, err)
	}
}

// awaitDurableState waits for durable to hold pending messages for an ack with every message
// through floor acked. The wait ends on that state, through the shared wait with no bound of its
// own (testwait.Until): the state follows the listener's ack of each message, which a loaded
// machine delays without anything being wrong.
func awaitDurableState(t *testing.T, client *bus.Client, durable string, pending int, floor uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the durable %s to hold %d pending ack with everything through %d acked", durable, pending, floor), func() (string, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, durable)
		if err != nil {
			t.Fatalf("read the durable %s: %v", durable, err)
		}
		return fmt.Sprintf("%d pending ack, ack floor %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == pending && info.AckFloor.Stream >= floor
	})
}

// awaitSessionConsumerStored waits for the state file of sessionID's consumer to hold the position
// the server reports for it, read through conn, a connection of the test's on the consumer's
// account (testnats.AwaitConsumerStored, which says why a delete of a one-copy consumer followed by
// a create of its name waits for that). A test calls it right before the step that has the
// listener delete the consumer after it delivered or was acked - a deregistration, a delete and
// its restore, a relay restart at the ack floor - once the server has taken every ack the test's
// session sent: the wait sees only the state the server already holds.
//
// A relay's restart at the ack floor deletes the consumer and creates it again when a message it
// delivered awaits an ack (bus.SessionConsumers.RestartAtFloor). So a row that leaves such a
// message calls this before the step that leads to that restart. After a SIGKILL the call may
// follow the kill. The killed pod changes the consumer no more, and its successor restarts the
// consumer only once it takes the lease over, a lease TTL or more after the killed pod's last
// renewal (leaseTTL).
func awaitSessionConsumerStored(t *testing.T, conn *natsgo.Conn, sessionID string) {
	t.Helper()
	testnats.AwaitConsumerStored(t, conn, bus.Stream, fixedConsumerName(t, sessionID))
}

// fixedConsumerName is sessionID's consumer name in the fixed consumer naming mode, which these
// rigs run in unless they say otherwise: s-<session id> (bus.SessionConsumerName).
func fixedConsumerName(t *testing.T, sessionID string) string {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	return name
}

// awaitSessionMachine waits for listener's GET /v1/sessions to list sessionID as registered
// through machineID, so a delivery through this listener reads that session entry. The wait ends
// on that listing, through the shared wait with no bound of its own (testwait.Until): the entry
// reaches the listener through its watch of the session bucket, which a loaded machine delays
// without anything being wrong.
func (p *listenerProcess) awaitSessionMachine(t *testing.T, sessionID, machineID string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener on port %d to list %s as registered through %s", p.port, sessionID, machineID), func() (string, bool) {
		status, body := callListener(t, p.port, http.MethodGet, "/v1/sessions", "")
		var listed []struct {
			SessionID string `json:"session_id"`
			MachineID string `json:"machine_id"`
		}
		if status == http.StatusOK && json.Unmarshal([]byte(body), &listed) == nil {
			for _, row := range listed {
				if row.SessionID == sessionID && row.MachineID == machineID {
					return "", true
				}
			}
		}
		return fmt.Sprintf("%d %s", status, body), false
	})
}

// onStillClock puts d's routes on still, a fake no row moves while d serves a request
// (listenerDeps.clock), and with them the registration consumer calls of the session-consumer
// connection d holds, if any (sessionDelivery.clock): every budget and read bound timed on either
// clock then stands still, so none of them ends a request because the machine is slow, the send
// route's budget (listenerSendRequestBudget) and the publish route's role delivery window
// (publishDeliveryWindow) among them. A bound a route times on the wall clock (GET /v1/sessions'
// read bound) runs as it does in production. It is called before d serves its first request. A row
// that waits one of the bounds on still out passes a fake of its own and moves it itself. It
// answers d.
func onStillClock(d *listenerDeps, still *clocktest.Fake) *listenerDeps {
	d.clock = still
	if d.consumers != nil {
		d.consumers.clock = still
	}
	return d
}

// clientResendPause is this rig's fallback wait before sending a refused call again: the longest
// wait envoy-client draws, LISTENER_CALL_RETRY_DELAY_MS (packages/contracts/src/envoy-session.ts).
const clientResendPause = contracts.ListenerCallRetryDelay

// registerAsTheClientDoes posts body to the listener's /v1/interests/subscribe as the test's
// shared-token caller and returns once the listener takes it (200), sending a 5xx again as the
// client a session runs does (postAsTheClientDoes). envoy-client sends a 5xx once more after a
// uniform wait of 125–250 ms (createEnvoyClient's request in packages/envoy-client/src/transport.ts;
// LISTENER_CALL_RETRY_DELAY_MS and LISTENER_CALL_ATTEMPTS in packages/contracts/src/envoy-session.ts),
// and pi-envoy and claude-envoy register again 20 to 40 s after a failed registration and then at
// every heartbeat (each plugin's heartbeat and its armRetry, whose delay is heartbeatRetryDelayMs
// of packages/envoy-client/src/envoy-settings.ts: ensureHeartbeat in
// packages/pi-envoy/extensions/envoy.ts, heartbeat in
// packages/claude-envoy/src/envoy-channel-server.ts). So a registration refused because the
// server answered the listener late - the 503 consumer_error of a session consumer call past its
// bound, or the bus-unavailable 503 of store work past its own - is a registration the session
// makes again, not one it never makes. A row that asserts a registration is refused must not use
// this helper.
func registerAsTheClientDoes(t *testing.T, port int, body string) {
	t.Helper()
	var request struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatalf("read the session id of the registration %s: %v", body, err)
	}
	postAsTheClientDoes(t, port, "/v1/interests/subscribe", body, "the registration of "+request.SessionID)
}

// postAsTheClientDoes posts body to the listener's path as the test's shared-token caller and
// returns once the listener takes it (200), sending again an answer a deployed client sends again
// (sentAgainByAClient). what names the call in the failure's text.
//
// Each such answer is sent again after its Retry-After when it carries one, else after this rig's
// fallback wait (clientResendPause), the client's longest draw. testwait.Until reports the last
// refusal. The client ignores Retry-After, but its plugins wait 20 to 40 s before the next
// registration. Honoring Retry-After here avoids retrying at 250 ms when the bus-unavailable
// response asks for a second. Any other status fails the row at once: the client does not retry
// it. A row that asserts the call is refused must not use this helper.
func postAsTheClientDoes(t *testing.T, port int, path, body, what string) {
	t.Helper()
	ctx := testwait.Context(t)
	var sent int
	var retryAt time.Time
	last := "no call was answered"
	testwait.Until(t, "the listener to accept "+what, func() (string, bool) {
		if testwait.Now().Before(retryAt) {
			return last, false
		}
		sent++
		post, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("build %s: %v", what, err)
		}
		post.Header.Set("Authorization", "Bearer "+listenerTestToken)
		post.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(post)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Sprintf("%s (call %d had no answer by then: %v)", last, sent, err), false
			}
			t.Fatalf("call %d of %s: %v", sent, what, err)
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatalf("call %d of %s: read the answer: %v", sent, what, err)
		}
		if response.StatusCode == http.StatusOK {
			return "", true
		}
		if !sentAgainByAClient(response.StatusCode) {
			t.Fatalf("call %d of %s: status %d: %s", sent, what, response.StatusCode, answer)
		}
		var refusal struct {
			Reason string `json:"reason"`
			Code   string `json:"code"`
		}
		_ = json.Unmarshal(answer, &refusal)
		reason := refusal.Reason
		if reason == "" {
			reason = refusal.Code
		}
		if reason == "" {
			reason = "none given"
		}
		pause, retryAfter := clientResendPause, response.Header.Get("Retry-After")
		if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
			pause = time.Duration(seconds) * time.Second
		}
		last = fmt.Sprintf("call %d of %s answered %d, reason %q, Retry-After %q: %s", sent, what, response.StatusCode, reason, retryAfter, bytes.TrimSpace(answer))
		retryAt = testwait.Now().Add(pause)
		t.Logf("%s; retrying after %s", last, pause)
		return last, false
	})
}

// sentAgainByAClient reports whether a deployed client sends again a request the listener answered
// with status: a 5xx or a 408, after which the request may have reached the server
// (mayHaveReachedServer, packages/contracts/src/http-status.ts).
func sentAgainByAClient(status int) bool {
	return status >= http.StatusInternalServerError || status == http.StatusRequestTimeout
}
