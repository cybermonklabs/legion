package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestListenerPrivateRecordFilterUpgradePreservesItsDurableAndUnreadMessages(t *testing.T) {
	t.Parallel()
	rig := newDurableRig(t, consumernames.ModeFixed, bus.WithReplicas(1))
	js := rig.client.JS()
	config := listenerDurableConfig(rig.client, rig.durable)
	config.FilterSubject, config.FilterSubjects = "", bus.StreamSubjects()
	config.DeliverPolicy, config.MaxAckPending = nats.DeliverAllPolicy, 1
	if _, err := js.AddConsumer(bus.Stream, &config); err != nil {
		t.Fatal(err)
	}
	received, err := js.SubscribeSync("", nats.Bind(bus.Stream, rig.durable), nats.ManualAck())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = received.Unsubscribe() })
	publish := func(subject, body string) {
		t.Helper()
		if _, err := js.Publish(subject, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	next := func(want string) *nats.Msg {
		t.Helper()
		msg, err := received.NextMsgWithContext(t.Context())
		if err != nil || string(msg.Data) != want {
			t.Fatalf("receive %s: %v, %v", want, msg, err)
		}
		return msg
	}
	publish("notifications.dispatch.record.AA.AA-1.plan.recorded", "acked")
	if err := next("acked").AckSync(); err != nil {
		t.Fatal(err)
	}
	publish("notifications.dispatch.record.AA.AA-1.step.recorded", "delivered-unacked")
	unacked := next("delivered-unacked")
	publish("notifications.dispatch.record.AA.AA-2.plan.recorded", "unread-public")
	before := testwait.Until(t, "the old durable to hold one acknowledged, one unacknowledged and one unread message", func() (*nats.ConsumerInfo, bool) {
		info, err := js.ConsumerInfo(bus.Stream, rig.durable)
		return info, err == nil && info.AckFloor.Consumer == 1 && info.NumAckPending == 1 && info.NumPending == 1
	})
	if _, err := correctListenerDurable(t.Context(), rig.client, before); err != nil {
		t.Fatal(err)
	}
	after, err := js.ConsumerInfo(bus.Stream, rig.durable)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Stream < before.AckFloor.Stream || after.AckFloor.Consumer < before.AckFloor.Consumer {
		t.Fatalf("upgrade replaced or rewound the durable: before %+v, after %+v", before, after)
	}
	if after.Config.FilterSubject != consumerFilterAll || len(after.Config.FilterSubjects) != 0 {
		t.Fatalf("the upgraded durable takes %q and %v, want every subject", after.Config.FilterSubject, after.Config.FilterSubjects)
	}
	bustest.CarryPrivateRecords(t, js)
	publish("private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded", "unread-private-plan")
	publish("private.BB.notifications.dispatch.record.BB.BB-1.step.recorded", "unread-private-step")
	if err := unacked.AckSync(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"unread-public", "unread-private-plan", "unread-private-step"} {
		if err := next(want).AckSync(); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Eventually(t, "the upgraded durable to acknowledge all owed messages", func() bool {
		info, err := js.ConsumerInfo(bus.Stream, rig.durable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= after.AckFloor.Stream
	})
}
