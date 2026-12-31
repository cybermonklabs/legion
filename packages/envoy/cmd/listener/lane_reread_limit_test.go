package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/nats-io/nats.go"
)

func TestAnUnreadLaneMessageGivesUpItsWakeAtTheDeliveryLimit(t *testing.T) {
	t.Parallel()
	harness := unplaceableHarness(t)
	const target = "ses_lane_read_limit"
	lane := noticeLaneOf(t, contracts.NoProject, target)
	addStreamSubject(t, harness.client.JS(), native.NoticePrefix+">")
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "lane-read-limit")
	item.Source = "envoy"
	acks := watchHarnessAcks(t)
	wakes := agentWakeProbe(t, harness)
	sends, err := harness.client.Conn.SubscribeSync("notifications.legion.>")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sends.Unsubscribe() })
	cfg := harness.config
	cfg.storedReader = &laneReReadStandIn{answer: func(string, uint64) (bus.StoredMessage, error) {
		return bus.StoredMessage{}, errors.New("the stored lane message remains unreadable")
	}}
	handler := jetStreamDeliveryHandler(cfg)
	run := startStoredDeliveryThrough(t, harness, func(ctx context.Context, msg *nats.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Error(err)
			return
		}
		if meta.NumDelivered < consumerMaxDeliver {
			_ = msg.Nak()
			return
		}
		handler(ctx, msg)
	}, target, lane, item, nats.Header{nats.MsgIdHdr: {writersID(t, native.NoticeKeptMessageID)}})
	if answer := acks.answer(t, run.consumer, run.seq, consumerMaxDeliver); !answer.acknowledged() {
		t.Fatalf("the durable path sent %s at delivery %d, want an acknowledgement", answer, consumerMaxDeliver)
	}
	lines := linesIn(harness.logs.String(), laneReadGivenUpLine, map[string]any{"session_id": target, "level": "WARN"})
	if len(lines) != 1 {
		t.Fatalf("last delivery still promises another delivery:\n%s", harness.logs.String())
	}
	if _, err := harness.client.JS().ConsumerInfo(bus.Stream, run.consumer); err != nil {
		t.Fatal(err)
	}
	if pending, _, _ := sends.Pending(); pending != 0 {
		t.Fatalf("unjudged notice handed off %d Legion messages", pending)
	}
	requireNoWake(t, newTestWakeReporter(t, harness.client), wakes, wakeKindAgent, target)
	stored, err := harness.client.NextStoredMessage(testwait.Context(t), lane, run.seq)
	if err != nil || stored.Sequence != run.seq {
		t.Fatalf("giving up its wake removed the session's copy: %+v %v", stored, err)
	}
	if strings.Contains(harness.logs.String(), fmt.Sprintf(`"delivered":%d`, consumerMaxDeliver+1)) {
		t.Fatal("handler processed a delivery past the configured limit")
	}
}
