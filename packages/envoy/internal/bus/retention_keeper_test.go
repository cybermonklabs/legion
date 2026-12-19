package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// The keeper must cover non-CI subjects even after another consumer is deleted.
func TestKeeperRetainsNonCIWhenAConsumerIsDeleted(t *testing.T) {
	t.Parallel()
	_, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Retention = nats.InterestPolicy
	cfg.Replicas = 1
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	keeper := AddressedDurableConfig()
	if _, err := js.AddConsumer(Stream, &keeper); err != nil {
		t.Fatalf("create the keeper on the full stream: %v", err)
	}
	other := nats.ConsumerConfig{Durable: "delivery-events-test", FilterSubject: "notifications.github.>", AckPolicy: nats.AckExplicitPolicy}
	if _, err := js.AddConsumer(Stream, &other); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish("notifications.github.example.repo.pr.7.review", []byte("review"))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteConsumer(Stream, other.Durable); err != nil {
		t.Fatal(err)
	}
	if _, err := js.GetMsg(Stream, ack.Sequence); err != nil {
		t.Fatalf("review lost after consumer deletion: %v", err)
	}
}

func TestKeeperDoesNotCoverCICopies(t *testing.T) {
	t.Parallel()
	_, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Retention = nats.InterestPolicy
	cfg.Replicas = 1
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	keeper := AddressedDurableConfig()
	if _, err := js.AddConsumer(Stream, &keeper); err != nil {
		t.Fatalf("create the keeper on the full stream: %v", err)
	}
	ack, err := js.Publish("notifications.github.example.repo.ci.workflow_job.completed", []byte("ci"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.GetMsg(Stream, ack.Sequence); err == nil {
		t.Fatal("CI message was retained without a CI reader")
	} else if err != nats.ErrMsgNotFound {
		t.Fatalf("read CI message: %v", err)
	}
}
