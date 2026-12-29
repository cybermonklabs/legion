//go:build odatrace

package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func forcedListenerClient(t *testing.T, urls []string, conn *natsgo.Conn, replicas int) *bus.Client {
	t.Helper()
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bus.ConnRequester{Conn: conn}, replicas, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	client, err := bus.ConnectOwningStream(urls, bus.WithReplicas(replicas), bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatalf("connect the listener's client: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func forcedDurableName(t *testing.T, client *bus.Client, durable string) string {
	t.Helper()
	record, _, err := client.SelectionStore().Read(testwait.Context(t), consumernames.DurableKey(durable))
	if err != nil {
		t.Fatalf("read the record of %s: %v", durable, err)
	}
	return record.Current
}
