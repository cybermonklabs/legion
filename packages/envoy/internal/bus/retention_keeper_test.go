package bus

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestKeeperFiltersAreAcceptedAndOverlappingControlIsRefused(t *testing.T) {
	t.Parallel()
	_, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	control := AddressedDurableConfig()
	control.Durable = "overlapping-control"
	control.FilterSubjects = append(control.FilterSubjects, "notifications.legion.wake")
	if _, err := js.AddConsumer(Stream, &control); err == nil {
		t.Fatal("server accepted overlapping legion filters")
	} else {
		var api *nats.APIError
		if !errors.As(err, &api) || api.ErrorCode != 10138 {
			t.Fatalf("overlap control returned %v; want JetStream error 10138", err)
		}
	}
	keeper := AddressedDurableConfig()
	if _, err := js.AddConsumer(Stream, &keeper); err != nil {
		t.Fatalf("create keeper: %v", err)
	}
}

// An older stream read must not remove a filter a newer build already added to the keeper.
func TestKeeperUpdatePreservesNewerFilters(t *testing.T) {
	t.Parallel()
	_, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	const future = "notifications.envoy.future.>"
	keeper := AddressedDurableConfig()
	keeper.FilterSubjects = slices.DeleteFunc(keeper.FilterSubjects, func(subject string) bool {
		return subject == "notifications.dispatch.>"
	})
	keeper.FilterSubjects = append(keeper.FilterSubjects, future)
	if _, err := js.AddConsumer(Stream, &keeper); err != nil {
		t.Fatalf("create newer keeper: %v", err)
	}
	if _, err := ensureAddressedDurable(testwait.Context(t), js, streamCarriedSubjects); err != nil {
		t.Fatalf("older build's keeper update: %v", err)
	}
	info, err := js.ConsumerInfo(Stream, AddressedDurable)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(info.Config.FilterSubjects, future) || !slices.Contains(info.Config.FilterSubjects, "notifications.dispatch.>") {
		t.Fatalf("keeper filters after older update = %v; want both %s and notifications.dispatch.>", info.Config.FilterSubjects, future)
	}
}

func TestOverlappingKeeperUnionDoesNotSwitchRetentionOrRemoveFilters(t *testing.T) {
	t.Parallel()
	_, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	keeper := AddressedDurableConfig()
	keeper.FilterSubjects = slices.DeleteFunc(keeper.FilterSubjects, func(subject string) bool {
		return subject == "notifications.dispatch.>"
	})
	keeper.FilterSubjects = append(keeper.FilterSubjects, "notifications.dispatch.issue.>")
	if _, err := js.AddConsumer(Stream, &keeper); err != nil {
		t.Fatalf("create the narrower keeper: %v", err)
	}
	logs := captureLogs()
	cfg.Retention = nats.InterestPolicy
	switched, err := holdAddressedLanes(testwait.Context(t), logs.logger, js, &cfg, &addressedLanes{})
	var api *nats.APIError
	if switched || !errors.As(err, &api) || api.ErrorCode != 10138 {
		t.Fatalf("overlapping union switched=%v error=%v; want error 10138 and no switch", switched, err)
	}
	if records := logs.recordsWithMsg(t, "envoy nats keeper filter union overlaps"); len(records) != 1 || records[0]["level"] != "ERROR" {
		t.Fatalf("overlap log = %v; want one ERROR", records)
	}
	info, err := js.ConsumerInfo(Stream, AddressedDurable)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keeper.FilterSubjects)
	slices.Sort(info.Config.FilterSubjects)
	if !slices.Equal(info.Config.FilterSubjects, keeper.FilterSubjects) {
		t.Fatalf("keeper filters changed to %v; want %v", info.Config.FilterSubjects, keeper.FilterSubjects)
	}
	if got := readStream(t, js, Stream).Config.Retention; got != nats.LimitsPolicy {
		t.Fatalf("retention = %s, want limits", got)
	}
}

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
	other := nats.ConsumerConfig{Durable: DispatchDeliveryDurable, FilterSubject: "notifications.github.>", AckPolicy: nats.AckExplicitPolicy}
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
	other.DeliverPolicy = nats.DeliverByStartSequencePolicy
	other.OptStartSeq = ack.Sequence
	if _, err := js.AddConsumer(Stream, &other); err != nil {
		t.Fatalf("re-create delivery-events at its floor: %v", err)
	}
	sub, err := js.PullSubscribe("notifications.github.>", other.Durable, nats.Bind(Stream, other.Durable))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
	if err != nil || len(messages) != 1 || messages[0].Subject != "notifications.github.example.repo.pr.7.review" {
		t.Fatalf("delivery-events after re-creation = %v, %v", messages, err)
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
		sub, err := js.PullSubscribe("notifications.github.*.*.ci.>", name, nats.Bind(Stream, name))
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

func TestInterestRetentionIsOptInAndDoesNotFightLimitsListeners(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	limits := startOnCluster(t, cluster, answered(t, WithReplicas(3), WithKeepInterval(testKeepInterval))...)
	js := cluster.JetStream(t)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.LimitsPolicy {
		t.Fatalf("default retention = %s, want limits", got)
	}
	if _, err := js.ConsumerInfo(Stream, AddressedDurable); err != nil {
		t.Fatalf("keeper is missing before switch: %v", err)
	}
	interest := startOnCluster(t, cluster, answered(t, WithReplicas(3), WithKeepInterval(testKeepInterval), WithInterestRetention(true))...)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.InterestPolicy {
		t.Fatalf("opted-in retention = %s, want interest", got)
	}
	keeperPasses(t, []*Client{limits, interest}, 4)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.InterestPolicy {
		t.Fatalf("retention after mixed settings = %s, want interest", got)
	}
}
