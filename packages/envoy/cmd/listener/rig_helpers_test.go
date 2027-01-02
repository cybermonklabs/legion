package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	natsgo "github.com/nats-io/nats.go"
)

func connectPublisher(t *testing.T, uri string) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{uri}, append([]bus.ConnectOption{bus.WithName("listener-test-publisher"), answeredRequests(t)}, eventPublisherBounds(t)...)...)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return client
}

func eventPublisherBounds(t *testing.T) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
	}
}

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

func publish(t *testing.T, client *bus.Client, item contracts.Envelope) {
	t.Helper()
	if err := client.Publish(item); err != nil {
		t.Fatalf("publish %s: %v", item.Topic, err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publish of %s: %v", item.Topic, err)
	}
}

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

func awaitSessionConsumerStored(t *testing.T, conn *natsgo.Conn, sessionID string) {
	t.Helper()
	testnats.AwaitConsumerStored(t, conn, bus.Stream, fixedConsumerName(t, sessionID))
}

func deleteStoredConsumer(t *testing.T, conn *natsgo.Conn, name string) error {
	t.Helper()
	if err := testnats.ConsumerStored(t, conn, bus.Stream, name); err != nil {
		return err
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		return err
	}
	return js.DeleteConsumer(bus.Stream, name)
}

func fixedConsumerName(t *testing.T, sessionID string) string {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	return name
}

func (p *listenerProcess) awaitSessionMachine(t *testing.T, sessionID, machineID string) {
	t.Helper()
	last := "no call was answered"
	testwait.Until(t, fmt.Sprintf("the listener on port %d to list %s as registered through %s", p.port, sessionID, machineID), func() (string, bool) {
		status, body, gaveUp := p.listInWait(t, "/v1/sessions")
		if gaveUp != nil {
			return fmt.Sprintf("%s; the next call had no answer by the give-up: %v", last, gaveUp), false
		}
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
		last = fmt.Sprintf("%d %s", status, body)
		return last, false
	})
}

func onStillClock(d *listenerDeps, still *clocktest.Fake) *listenerDeps {
	d.clock = still
	if d.consumers != nil {
		d.consumers.clock = still
	}
	return d
}

const clientResendPause = contracts.ListenerCallRetryDelay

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

func postAsTheClientDoes(t *testing.T, port int, path, body, what string) {
	t.Helper()
	ctx := testwait.Context(t)
	transport := &http.Transport{DialContext: (&net.Dialer{}).DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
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
		response, err := client.Do(post)
		if err != nil {
			if testwait.PastGiveUp(ctx) {
				return fmt.Sprintf("%s (call %d had no answer by then: %v)", last, sent, err), false
			}
			t.Fatalf("call %d of %s: %v", sent, what, err)
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			if testwait.PastGiveUp(ctx) {
				return fmt.Sprintf("%s (call %d's answer was cut off by then: %v)", last, sent, err), false
			}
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

func sentAgainByAClient(status int) bool {
	return status >= http.StatusInternalServerError || status == http.StatusRequestTimeout
}
