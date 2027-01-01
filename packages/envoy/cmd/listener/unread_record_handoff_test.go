package main

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func sessionDirectGetDenied(deny ...string) string {
	bucket := "KV_" + bus.SessionBucket
	return listenerGrantConfig(append([]string{"$JS.API.DIRECT.GET." + bucket, "$JS.API.DIRECT.GET." + bucket + ".>"}, deny...)...)
}

func unreadHandoffRig(t *testing.T, sessionID string, named bool, deny ...string) (*bus.Client, listenerDeliveryHarness, *clocktest.Fake) {
	t.Helper()
	server, uri := testnats.StartConfig(t, listenerGrantConfig(), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(t, client)
	fake := clocktest.New(time.Unix(0, 0))
	harness.config.clock = fake
	harness.sessions.StopWatch()
	agents, err := legionagents.Open(t.Context(), client.Conn, append(handoffRegistryOptions(t), legionagents.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	if named {
		putLegionAgent(t, agents, legionAgentEntry(sessionID, "INFRA-204", "implementer"))
	}
	stateAnswering(t, agents, "infra", true)
	harness.config.handoff = &legionHandoff{
		client: harness.config.client, registry: harness.config.registry, sessions: harness.config.sessions,
		agents: newLegionAgentRegistry(agents), logger: logging.NewWithWriter("test", harness.logs),
		clock: heldToTheGiveUp(t),
	}
	harness.config.handoffGiveUpClock = heldToTheGiveUp(t)
	if err := server.Reload(t, sessionDirectGetDenied(deny...)); err != nil {
		t.Fatalf("leave the session bucket's direct gets out of the grant: %v", err)
	}
	return client, harness, fake
}

func deliverLastTwo(t *testing.T, harness listenerDeliveryHarness, fake *clocktest.Fake, sessionID string) (unplaceableDeliveryRun, uint64) {
	t.Helper()
	run, seen := startAloneDelivery(t, harness, sessionID, func(msg *natsgo.Msg, meta *natsgo.MsgMetadata) bool {
		if meta.NumDelivered < consumerMaxDeliver-1 {
			if err := msg.Nak(); err != nil {
				t.Errorf("send back an early delivery of %s: %v", sessionID, err)
			}
			return false
		}
		return true
	}, nil)
	endUnansweredReads(t, fake, 2)
	seen.awaitSeen(t, 2)
	count, seq := seen.seen()
	if len(count) != 2 || count[0] != consumerMaxDeliver-1 || count[1] != consumerMaxDeliver {
		t.Errorf("the handler saw deliveries %v, want %d and %d", count, consumerMaxDeliver-1, consumerMaxDeliver)
	}
	unread := deliveryRecords(t, harness.logs.String(), "listener agent record unread")
	if len(unread) != 1 || unread[0].Level != "WARN" || unread[0].SessionID != sessionID || unread[0].EventID != run.item.EventID || unread[0].Error == "" {
		t.Errorf("want one WARN that the record of %s was not read, naming event %s and the read's error, got %+v", sessionID, run.item.EventID, unread)
	}
	return run, seq
}

func TestTheLastDeliveryAfterAnUnansweredRecordReadOffersTheHandoff(t *testing.T) {
	t.Parallel()
	t.Run("a stopped Legion agent the registry names is handed to its daemon, with no wake", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_unread_last_handoff"
		client, harness, fake := unreadHandoffRig(t, sessionID, true)
		run, seq := deliverLastTwo(t, harness, fake, sessionID)

		logs := harness.logs.String()
		count, data := handoffs(t, client, sessionID)
		if count != 1 {
			t.Fatalf("the stream holds %d hand-offs for %s, want the last delivery's one:\n%s", count, sessionID, logs)
		}
		if wire := decodeHandoff(t, data); wire.TargetSession != sessionID || wire.OriginalTopic != run.item.Topic || wire.Project != "infra" {
			t.Errorf("the stored hand-off is %+v, want the message on %s handed to %s under the project infra", wire, run.item.Topic, sessionID)
		}
		if lines := deliveryRecords(t, logs, "listener agent handed off to its legion daemon"); len(lines) != 1 || lines[0].SessionID != sessionID || lines[0].EventID != run.item.EventID {
			t.Errorf("want one hand-off line naming %s and event %s, got %+v", sessionID, run.item.EventID, lines)
		}
		if got := counterValue(t, metricsBody(t, harness), deliveredSeries("handed_off")); got != 1 {
			t.Errorf("%s = %d, want 1", deliveredSeries("handed_off"), got)
		}
		if got := storedWakeCount(t, client); got != 0 {
			t.Errorf("the stream holds %d wake reports, want none: the message was handed off", got)
		}
		if reports := deliveryRecords(t, logs, "listener agent wake reported"); len(reports) != 0 {
			t.Errorf("want no wake line beside the hand-off, got %+v", reports)
		}
		requireNoException(t, run)
		awaitDurableState(t, client, run.consumer, 0, seq)
	})

	t.Run("control: a session the registry does not name is woken", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_unread_last_wake"
		client, harness, fake := unreadHandoffRig(t, sessionID, false)
		run, seq := deliverLastTwo(t, harness, fake, sessionID)

		logs := harness.logs.String()
		if got := storedWakeCount(t, client); got != 1 {
			t.Errorf("the stream holds %d wake reports after the last delivery, want one", got)
		}
		if reports := deliveryRecords(t, logs, "listener agent wake reported"); len(reports) != 1 || reports[0].SessionID != sessionID || reports[0].EventID != run.item.EventID {
			t.Errorf("want one wake line naming %s and event %s, got %+v", sessionID, run.item.EventID, reports)
		}
		if count, data := handoffs(t, client, sessionID); count != 0 {
			t.Errorf("the stream holds %d hand-offs for %s, want none: the registry names no such agent; the last: %s", count, sessionID, data)
		}
		if lines := deliveryRecords(t, logs, "listener agent handed off to its legion daemon"); len(lines) != 0 {
			t.Errorf("want no hand-off line, got %+v", lines)
		}
		requireNoException(t, run)
		awaitDurableState(t, client, run.consumer, 0, seq)
	})
}

func TestAFailedLastDeliveryHandoffLogsErrorAndReportsNoWake(t *testing.T) {
	t.Parallel()
	t.Run("a stopped Legion agent whose hand-off the grant refuses is logged at ERROR, with no wake", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_unread_last_handoff_refused"
		client, harness, fake := unreadHandoffRig(t, sessionID, true, listenerwire.LegionHandoffSubject("infra", sessionID))
		harness.config.undecided.begin(0, 0, time.Now().Add(-undecidedDelayMax))
		run, seq := deliverLastTwo(t, harness, fake, sessionID)
		awaitDurableState(t, client, run.consumer, 0, seq)

		logs := harness.logs.String()
		failed := deliveryRecords(t, logs, "listener legion hand-off failed")
		if len(failed) != 1 || failed[0].Level != "ERROR" || failed[0].SessionID != sessionID || failed[0].EventID != run.item.EventID ||
			failed[0].DeliveryStatus != "failed" || !strings.Contains(failed[0].Error, bus.ErrPublishDenied.Error()) {
			t.Errorf("want one ERROR that the hand-off of %s failed, naming event %s, delivery_status failed and the grant's refusal (%q), got %+v:\n%s",
				sessionID, run.item.EventID, bus.ErrPublishDenied, failed, logs)
		}
		ended := linesIn(logs, lastTryFailedLine, map[string]any{"level": "WARN", "event_id": run.item.EventID, "stream_seq": float64(seq), "delivered": float64(consumerMaxDeliver)})
		if len(ended) != 1 {
			t.Errorf("want one WARN %q naming event %s and its 20th delivery, got %v:\n%s", lastTryFailedLine, run.item.EventID, ended, logs)
		}
		body := metricsBody(t, harness)
		if got := counterValue(t, body, deliveredSeries("failed")); got != 1 {
			t.Errorf("%s = %d, want 1", deliveredSeries("failed"), got)
		}
		if got := counterValue(t, body, nakedCounter); got != 1 {
			t.Errorf("%s = %d, want 1: only the 19th delivery is sent back", nakedCounter, got)
		}
		if got := storedWakeCount(t, client); got != 0 {
			t.Errorf("the stream holds %d wake reports, want none: the failed hand-off is the message's outcome", got)
		}
		if reports := deliveryRecords(t, logs, "listener agent wake reported"); len(reports) != 0 {
			t.Errorf("want no wake line beside the failed hand-off, got %+v", reports)
		}
		if count, data := handoffs(t, client, sessionID); count != 0 {
			t.Errorf("the stream holds %d hand-offs for %s, want none: the grant refused its publish; the last: %s", count, sessionID, data)
		}
		if lines := deliveryRecords(t, logs, "listener agent handed off to its legion daemon"); len(lines) != 0 {
			t.Errorf("want no hand-off line, got %+v", lines)
		}
	})

	t.Run("control: a session the registry does not name is woken under the same grant", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_unread_last_handoff_refused_wake"
		client, harness, fake := unreadHandoffRig(t, sessionID, false, listenerwire.LegionHandoffSubject("infra", sessionID))
		run, _ := deliverLastTwo(t, harness, fake, sessionID)

		logs := harness.logs.String()
		if got := storedWakeCount(t, client); got != 1 {
			t.Errorf("the stream holds %d wake reports after the last delivery, want one:\n%s", got, logs)
		}
		if reports := deliveryRecords(t, logs, "listener agent wake reported"); len(reports) != 1 || reports[0].SessionID != sessionID || reports[0].EventID != run.item.EventID {
			t.Errorf("want one wake line naming %s and event %s, got %+v", sessionID, run.item.EventID, reports)
		}
		if failed := deliveryRecords(t, logs, "listener legion hand-off failed"); len(failed) != 0 {
			t.Errorf("want no failed hand-off line, got %+v", failed)
		}
	})
}
