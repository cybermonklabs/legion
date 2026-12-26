package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestListenerPrivateRecordFilterUpgradePreservesItsDurableAndUnreadMessages(t *testing.T) {
	t.Parallel()
	rig := newDurableRig(t, consumernames.ModeFixed, bus.WithReplicas(1))
	js := rig.client.JS()
	oldSubjects := slices.DeleteFunc(slices.Clone(bus.StreamSubjects()), func(subject string) bool {
		return strings.HasPrefix(subject, "private.")
	})
	config := listenerDurableConfig(rig.client, rig.durable, oldSubjects)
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
	before, err := js.ConsumerInfo(bus.Stream, rig.durable)
	if err != nil {
		t.Fatal(err)
	}
	if before.AckFloor.Consumer != 1 || before.NumAckPending != 1 || before.NumPending != 1 {
		t.Fatalf("old durable does not hold the expected cursor and owed messages: %+v", before)
	}
	if err := ensureFixedDurable(t.Context(), rig.client, rig.durable, bus.StreamSubjects(), nil); err != nil {
		t.Fatal(err)
	}
	after, err := js.ConsumerInfo(bus.Stream, rig.durable)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Stream < before.AckFloor.Stream || after.AckFloor.Consumer < before.AckFloor.Consumer {
		t.Fatalf("upgrade replaced or rewound the durable: before %+v, after %+v", before, after)
	}
	if !slices.Contains(after.Config.FilterSubjects, "private.*.notifications.dispatch.record.>") {
		t.Fatalf("upgrade did not add the narrow private record family: %v", after.Config.FilterSubjects)
	}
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
	if err := correctListenerDurable(t.Context(), rig.client, after, oldSubjects); err != nil {
		t.Fatal(err)
	}
	again, err := js.ConsumerInfo(bus.Stream, rig.durable)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Created.Equal(before.Created) || !slices.Contains(again.Config.FilterSubjects, "private.*.notifications.dispatch.record.>") {
		t.Fatalf("a compatible owner using an older declaration removed private coverage: %+v", again)
	}
	for _, filter := range oldSubjects {
		if !slices.ContainsFunc(again.Config.FilterSubjects, func(subject string) bool { return bus.SubjectContains(subject, filter) }) {
			t.Errorf("the update lost old filter %s: %v", filter, again.Config.FilterSubjects)
		}
	}
	testwait.Eventually(t, "the upgraded durable to acknowledge all owed messages", func() bool {
		info, err := js.ConsumerInfo(bus.Stream, rig.durable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= again.AckFloor.Stream
	})
}
