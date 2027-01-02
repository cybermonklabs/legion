package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStartLeavesPrivateSubjectsOutOfClickHousesDurable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		found []string
	}{
		{"which it makes", nil},
		{"which it finds", []string{"notifications.dispatch.>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			js := client.JS()
			bustest.CarryPrivateRecords(t, js)
			if row.found != nil {
				earlier := bus.ClickHouseDurableConfig()
				earlier.FilterSubjects = row.found
				if _, err := js.AddConsumer(bus.Stream, &earlier); err != nil {
					t.Fatalf("make the earlier build's durable: %v", err)
				}
			}
			if err := client.EnsureClickHouseDurable(ctx); err != nil {
				t.Fatalf("make or find the durable: %v", err)
			}
			const public = "notifications.dispatch.record.PUB.PUB-1.plan.recorded"
			for _, subject := range []string{"private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "private.PRIV.notifications.legion.wake", public} {
				if _, err := js.Publish(subject, []byte("{}")); err != nil {
					t.Fatalf("store %s: %v", subject, err)
				}
			}
			reader, err := js.PullSubscribe("", bus.ClickHouseDurable, natsgo.Bind(bus.Stream, bus.ClickHouseDurable))
			if err != nil {
				t.Fatalf("read the durable: %v", err)
			}
			messages, err := reader.Fetch(1, natsgo.Context(ctx))
			if err != nil || len(messages) != 1 || messages[0].Subject != public {
				t.Fatalf("the durable's first message: %v (%v), want the one on %s", messages, err, public)
			}
			if info, err := js.ConsumerInfo(bus.Stream, bus.ClickHouseDurable); err != nil || info.NumPending != 0 {
				t.Fatalf("the durable after the public record: %+v (%v), want nothing more", info, err)
			}
		})
	}
}
