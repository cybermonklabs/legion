//go:build unix

// Package hubcomparetest supplies the real store and reader fixture shared by admission tests.
package hubcomparetest

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// Cluster starts three servers with an age-limited rewritten key, a one-copy watch,
// and a non-age-limited stream whose durable reader inherits three copies.
func Cluster(t *testing.T) *testnats.Cluster {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	js := cluster.JetStream(t)
	if _, err := js.AddStream(&nats.StreamConfig{Name: "BUSY", Subjects: []string{"busy.>"}, Storage: nats.FileStorage, Replicas: 3, MaxMsgsPerSubject: 1, MaxAge: time.Hour}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if _, err := js.Publish("busy.key", []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := js.AddConsumer("BUSY", &nats.ConsumerConfig{Durable: "watch", AckPolicy: nats.AckExplicitPolicy, Replicas: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "NO_AGE", Subjects: []string{"no_age"}, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer("NO_AGE", &nats.ConsumerConfig{Durable: "inherited", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitStreamStored(t, "$G", "BUSY", 3, 5)
	return cluster
}
