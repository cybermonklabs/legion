//go:build odatrace

package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	"github.com/sjawhar/envoy/internal/testwait"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	"github.com/sjawhar/envoy/internal/testnats"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
)

// The steps of the listener's forced-order rows that name the consumer naming mode, swapped for the
// fixed build's own to run the race regressions at the build before this one.

// forcedListenerClient is the listener's client in the fresh mode on urls, over a selection bucket
// conn makes as the operator's create-bucket does, and the rest of the table conn's provisioning
// makes at replicas copies (preCutStore).
func forcedListenerClient(t *testing.T, urls []string, conn *natsgo.Conn, replicas int) *bus.Client {
	t.Helper()
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bus.ConnRequester{Conn: conn}, replicas, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	testnats.ProvisionedConn(t, conn, preCutStore(testnats.WithReplicas(replicas))...)
	client, err := bus.Connect(urls, bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatalf("connect the listener's client: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// forcedDurableName is the physical name of the listener's durable named durable now: its record's
// current.
func forcedDurableName(t *testing.T, client *bus.Client, durable string) string {
	t.Helper()
	record, _, err := client.SelectionStore().Read(testwait.Context(t), consumernames.DurableKey(durable))
	if err != nil {
		t.Fatalf("read the record of %s: %v", durable, err)
	}
	return record.Current
}
