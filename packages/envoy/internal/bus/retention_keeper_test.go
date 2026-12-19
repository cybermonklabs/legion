package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestKeeperRetainsNonCIUntilMaxAge(t *testing.T) {
	t.Parallel()
	_, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Retention = nats.InterestPolicy
	cfg.Replicas = 1
	cfg.MaxAge = 2 * time.Second
	cfg.Duplicates = time.Second
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	keeper := AddressedDurableConfig()
	if _, err := js.AddConsumer(Stream, &keeper); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish("notifications.dispatch.issue.TEST-1.updated", []byte("event"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.GetMsg(Stream, ack.Sequence); err != nil {
		t.Fatalf("non-CI message not retained: %v", err)
	}
	testwait.Eventually(t, "message to expire at MaxAge", func() bool {
		_, err := js.GetMsg(Stream, ack.Sequence)
		return errors.Is(err, nats.ErrMsgNotFound)
	})
}

func TestCICopyLeavesAfterBothReadersAcknowledge(t *testing.T) {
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
		t.Fatal(err)
	}
	for _, name := range []string{"ci-one", "ci-two"} {
		reader := nats.ConsumerConfig{Durable: name, FilterSubject: "notifications.github.*.*.ci.>", AckPolicy: nats.AckExplicitPolicy}
		if _, err := js.AddConsumer(Stream, &reader); err != nil {
			t.Fatal(err)
		}
	}
	ack, err := js.Publish("notifications.github.example.repo.ci.workflow_job.completed", []byte("ci"))
	if err != nil {
		t.Fatal(err)
	}
	for index, name := range []string{"ci-one", "ci-two"} {
		sub, err := js.PullSubscribe("", name, nats.Bind(Stream, name))
		if err != nil {
			t.Fatal(err)
		}
		messages, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
		if err != nil || len(messages) != 1 {
			t.Fatalf("fetch %s: %d messages, %v", name, len(messages), err)
		}
		if err := messages[0].AckSync(); err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			if _, err := js.GetMsg(Stream, ack.Sequence); err != nil {
				t.Fatalf("CI copy lost before both readers acknowledged: %v", err)
			}
		}
	}
	testwait.Eventually(t, "CI copy to leave after both acknowledgements", func() bool {
		_, err := js.GetMsg(Stream, ack.Sequence)
		return errors.Is(err, nats.ErrMsgNotFound)
	})
}

// A single-replica counting consumer is rejected on an interest stream with three replicas.
func TestPassedOverCountOnThreeCopyInterestStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	owner := startOnCluster(t, cluster, answered(t, WithReplicas(3), WithInterestRetention(true))...)
	const subject = "notifications.team.narrowed"
	publishStored(t, owner, subject, "one")
	publishStored(t, owner, subject, "two")
	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	count, err := consumers.pendingOn(testwait.Context(t), "s-test", subject, 1)
	if err != nil || count != 2 {
		t.Fatalf("pendingOn = %d, %v; want two messages", count, err)
	}
}
