package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func publishCount(t *testing.T, registry *metrics.Registry, cell string) string {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(response.Body.String()) {
		if value, ok := strings.CutPrefix(line, cell+" "); ok {
			return strings.TrimSpace(value)
		}
	}
	t.Fatalf("the registry serves no %s", cell)
	return ""
}

// The counter reads the native acknowledgements of both asynchronous transports, including
// Duplicate, not their error-only completion channels. A local no-send is not a retry.
func TestNativePublishEvidenceKeepsAcknowledgementsAndRefusals(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	met := metrics.New()
	counts := NewPublishes(met)
	operation := counts.Begin("dispatch_outbox")
	window := client.WindowUntil(nil)
	window.ObservePublishes(operation.Observe)
	item := contracts.Envelope{EventID: "native-publish", Source: "dispatch", Topic: "notifications.dispatch.issue.TT.TT-1.message.created", DedupeKey: "dispatch.native-publish"}
	for range 2 {
		if err := <-window.PublishAsync(item); err != nil {
			t.Fatal(err)
		}
	}
	holder := "notifications.agent.native-publish"
	for range 2 {
		if err := <-window.Request(holder, item, RequestOptions{MsgID: ForwardMsgID(item.DedupeKey, holder)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-window.PublishAsync(contracts.Envelope{Topic: "not.captured"}); err == nil {
		t.Fatal("an uncaptured subject was accepted")
	}
	operation.Finish()
	for cell, want := range map[string]string{
		`envoy_logical_publishes_total{producer="dispatch_outbox",transport="other"}`: "1",
		`envoy_logical_publish_records_total{producer="dispatch_outbox"}`:             "2",
		`envoy_logical_publish_retries_total{producer="dispatch_outbox"}`:             "2",
	} {
		if got := publishCount(t, met, cell); got != want {
			t.Errorf("%s = %s, want %s", cell, got, want)
		}
	}
	info, err := client.JS().StreamInfo(Stream)
	if err != nil || info.State.Msgs != 2 {
		t.Fatalf("stream holds %+v (%v), want two native records", info, err)
	}
}

func TestSynchronousPublishEvidenceCountsOnlyNativeStorage(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, WithReplicas(1), WithStreamMaxBytes(16<<10))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	met := metrics.New()
	operation := NewPublishes(met).Begin("listener_publish")
	ctx := WithPublishObserver(context.Background(), operation.Observe)
	item := contracts.Envelope{EventID: "sync-native", Source: "dispatch", Topic: "notifications.github.native.publish", DedupeKey: "dispatch.sync-native"}
	for range 2 {
		ack, err := client.PublishAckWithin(ctx, item)
		if err != nil || ack.Sequence == 0 {
			t.Fatalf("ack=%+v err=%v", ack, err)
		}
	}
	testnats.FillStream(t, client.JS(), Stream, "notifications.github.native.fill")
	item.DedupeKey = "dispatch.refused-native"
	if _, err := client.PublishAckWithin(ctx, item); err == nil {
		t.Fatal("the full stream accepted the new message")
	}
	operation.Finish()
	for cell, want := range map[string]string{
		`envoy_logical_publishes_total{producer="listener_publish",transport="jetstream"}`: "1",
		`envoy_logical_publish_records_total{producer="listener_publish"}`:                 "1",
		`envoy_logical_publish_retries_total{producer="listener_publish"}`:                 "2",
	} {
		if got := publishCount(t, met, cell); got != want {
			t.Errorf("%s = %s, want %s", cell, got, want)
		}
	}
}

// Native Duplicate acknowledgements cannot resolve unknown outcomes, even with the same
// destination and message id. Producer tests exercise these transitions over real HTTP and NATS.
func TestUnknownPublishEvidenceRequiresItsOwnIdentity(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	counts := NewPublishes(met)
	first := counts.Begin("webhook")
	unknown := PublishObservation{Subject: "notifications.github.a", MsgID: "one", Transport: "jetstream", Sent: true, Err: context.DeadlineExceeded}
	first.Observe(unknown)
	duplicate := unknown
	duplicate.Err, duplicate.Acknowledged, duplicate.Ack = nil, true, StoredAck{Sequence: 7, Duplicate: true, Resent: true}
	other := duplicate
	other.Subject = "notifications.github.b"
	first.Observe(other)
	second := counts.Begin("webhook")
	second.Observe(duplicate)
	second.Finish()
	first.Observe(duplicate)
	first.Finish()
	for name, want := range map[string]string{"records": "0", "retries": "3"} {
		cell := fmt.Sprintf(`envoy_logical_publish_%s_total{producer="webhook"}`, name)
		if got := publishCount(t, met, cell); got != want {
			t.Errorf("%s = %s, want %s", cell, got, want)
		}
	}
}

func TestANewNativeRecordDoesNotResolveAnEarlierLostAcknowledgement(t *testing.T) {
	// Not parallel: captures the default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	met := metrics.New()
	operation := NewPublishes(met).Begin(ProducerWebhook)
	unknown := PublishObservation{Subject: "notifications.github.lost", MsgID: "lost", Transport: TransportJetStream, Sent: true}
	operation.Observe(unknown)
	next := unknown
	next.Acknowledged, next.Ack = true, StoredAck{Sequence: 2}
	operation.Observe(next)
	operation.Finish()
	operation.Finish()
	operation.Unresolved()
	for name, want := range map[string]string{"records": "1", "retries": "0"} {
		cell := fmt.Sprintf(`envoy_logical_publish_%s_total{producer="webhook"}`, name)
		if got := publishCount(t, met, cell); got != want {
			t.Errorf("%s = %s, want %s", cell, got, want)
		}
	}
	var warnings int
	for _, record := range logs.Records() {
		if record.Message == "envoy logical publish ownership unresolved" {
			warnings++
			if record.Level != slog.LevelWarn {
				t.Errorf("unresolved outcome logged at %s, want WARN", record.Level)
			}
		}
	}
	if warnings != 1 {
		t.Fatalf("unresolved WARN count = %d, want 1", warnings)
	}
}

func TestLocalNoSendEvidenceCannotRecoverAnotherHandlingsStoredRecord(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"forward window ended", "forward max payload", "stored max payload", "stored reconnect buffer"} {
		t.Run(kind, func(t *testing.T) {
			_, url := testnats.Start(t)
			proxy := testnats.StartProxy(t, url)
			client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			item := contracts.Envelope{EventID: "local-no-send", Source: "dispatch", Topic: "notifications.github.native.local-no-send", DedupeKey: "dispatch.local-no-send"}
			msgID := ForwardMsgID(item.DedupeKey, item.Topic)
			earlier, err := client.PublishStoredAck(context.Background(), item.Topic, item, msgID)
			if err != nil || earlier.Sequence == 0 || earlier.Duplicate {
				t.Fatalf("earlier handling's native acknowledgement = %+v, %v; want one new record", earlier, err)
			}
			met := metrics.New()
			operation := NewPublishes(met).Begin("listener_publish")
			ctx := WithPublishObserver(context.Background(), operation.Observer())
			live, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			large := item
			large.Payload = strings.Repeat("x", int(client.Connection().MaxPayload())+1)
			forward := strings.HasPrefix(kind, "forward")
			switch kind {
			case "forward window ended":
				// A context with no shown deadline reaches publishConfirmed with its window
				// already spent. The native publish is never called.
				_, err = client.StartRequestStoredWithin(ctx, item.Topic, item, msgID, Keep{})
				if !errors.Is(err, ErrWindowEndedBeforePublish) {
					t.Fatalf("unstarted forward = %v, want ErrWindowEndedBeforePublish", err)
				}
			case "forward max payload":
				_, err = client.StartRequestStoredWithin(live, item.Topic, large, msgID, Keep{})
				if !errors.Is(err, ErrTooLarge) {
					t.Fatalf("oversized forward = %v, want ErrTooLarge", err)
				}
			case "stored max payload":
				_, err = client.PublishStoredAck(live, item.Topic, large, msgID)
				if !errors.Is(err, ErrTooLarge) {
					t.Fatalf("oversized stored send = %v, want ErrTooLarge", err)
				}
			case "stored reconnect buffer":
				// Cut only after ensureConn succeeded and sendStored took its native JS
				// context. nats.go then refuses the actual publish without buffering it.
				conn := client.Connection()
				client.beforeStoredSend = func(bool) {
					proxy.Cut()
					testwait.Until(t, "the connection reconnecting before the native send", func() (bool, bool) {
						reconnecting := conn.IsReconnecting()
						return reconnecting, reconnecting
					})
				}
				_, err = client.PublishStoredAck(live, item.Topic, item, msgID)
				client.beforeStoredSend = nil
				proxy.Restore()
				if !errors.Is(err, nats.ErrReconnectBufExceeded) {
					t.Fatalf("unbuffered stored send = %v, want native ErrReconnectBufExceeded", err)
				}
				testwait.Until(t, "the client connected again", func() (bool, bool) {
					connected := client.Connected()
					return connected, connected
				})
			}
			if errors.Is(err, ErrUnacknowledged) {
				t.Fatalf("a proven local no-send was reported as possibly stored: %v", err)
			}
			for _, name := range []string{"records", "retries"} {
				cell := fmt.Sprintf(`envoy_logical_publish_%s_total{producer="listener_publish"}`, name)
				if got := publishCount(t, met, cell); got != "0" {
					t.Errorf("after the local refusal: %s = %s, want 0", cell, got)
				}
			}
			var duplicate StoredAck
			if forward {
				var pending *PendingForward
				pending, err = client.StartRequestStoredWithin(live, item.Topic, item, msgID, Keep{})
				if err == nil {
					duplicate, err = pending.Wait()
				}
			} else {
				duplicate, err = client.PublishStoredAck(live, item.Topic, item, msgID)
			}
			if err != nil || !duplicate.Duplicate || duplicate.Sequence != earlier.Sequence {
				t.Fatalf("later native acknowledgement = %+v, %v; want Duplicate of %+v", duplicate, err, earlier)
			}
			operation.Finish()
			for name, want := range map[string]string{"records": "0", "retries": "1"} {
				cell := fmt.Sprintf(`envoy_logical_publish_%s_total{producer="listener_publish"}`, name)
				if got := publishCount(t, met, cell); got != want {
					t.Errorf("after the old copy's Duplicate: %s = %s, want %s", cell, got, want)
				}
			}
			transport := "jetstream"
			if forward {
				transport = "core"
			}
			cell := fmt.Sprintf(`envoy_logical_publishes_total{producer="listener_publish",transport=%q}`, transport)
			if got := publishCount(t, met, cell); got != "1" {
				t.Errorf("%s = %s, want 1: the local refusal must retain its selected transport", cell, got)
			}
			info, err := client.JS().StreamInfo(Stream)
			if err != nil || info.State.Msgs != 1 {
				t.Fatalf("stream holds %+v (%v), want only the earlier handling's record", info, err)
			}
		})
	}
}

func TestServerNoRespondersIsPublishRetryEvidence(t *testing.T) {
	t.Parallel()
	for _, forward := range []bool{false, true} {
		t.Run(fmt.Sprintf("forward=%t", forward), func(t *testing.T) {
			_, url := testnats.Start(t)
			client, err := ConnectOwningStream([]string{url}, WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			met := metrics.New()
			operation := NewPublishes(met).Begin("listener_publish")
			ctx, cancel := context.WithTimeout(WithPublishObserver(context.Background(), operation.Observer()), 5*time.Second)
			defer cancel()
			item := contracts.Envelope{EventID: "native-no-responders", Source: "dispatch", Topic: "native.no.stream", DedupeKey: "dispatch.native-no-responders"}
			msgID := ForwardMsgID(item.DedupeKey, item.Topic)
			if forward {
				pending, startErr := client.StartRequestStoredWithin(ctx, item.Topic, item, msgID, Keep{})
				if startErr != nil {
					t.Fatal(startErr)
				}
				_, err = pending.Wait()
				if !errors.Is(err, ErrForwardNotStored) || !errors.Is(err, nats.ErrNoResponders) {
					t.Fatalf("native forward refusal = %v, want ErrForwardNotStored wrapping ErrNoResponders", err)
				}
			} else {
				_, err = client.PublishStoredAck(ctx, item.Topic, item, msgID)
				if !errors.Is(err, nats.ErrNoStreamResponse) {
					t.Fatalf("native stored refusal = %v, want ErrNoStreamResponse", err)
				}
			}
			operation.Finish()
			for name, want := range map[string]string{"records": "0", "retries": "1"} {
				cell := fmt.Sprintf(`envoy_logical_publish_%s_total{producer="listener_publish"}`, name)
				if got := publishCount(t, met, cell); got != want {
					t.Errorf("%s = %s, want %s", cell, got, want)
				}
			}
		})
	}
}
