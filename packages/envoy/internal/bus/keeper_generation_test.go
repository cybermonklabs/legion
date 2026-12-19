package bus

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
)

// The new keeper exists before the previous generation is deleted on an interest stream.
func TestNewGenerationKeeperRetiresOldWithoutLosingMessages(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = stampGeneration(nil)
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	old := AddressedDurableConfig()
	old.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration-1)
	old.FilterSubjects = slices.DeleteFunc(old.FilterSubjects, func(s string) bool { return s == "notifications.dispatch.>" })
	if _, err := js.AddConsumer(Stream, &old); err != nil {
		t.Fatalf("create previous keeper: %v", err)
	}
	ack, err := js.Publish("notifications.github.example.repo.pr.7.review", []byte("review"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Retention = nats.InterestPolicy
	if _, err := js.UpdateStream(&cfg); err != nil {
		t.Fatalf("switch test stream to interest: %v", err)
	}
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true))...)
	current := fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)
	if _, err := js.ConsumerInfo(Stream, current); err != nil {
		t.Fatalf("current generation keeper %s: %v", current, err)
	}
	if _, err := js.ConsumerInfo(Stream, old.Durable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("previous keeper after retirement: %v", err)
	}
	if _, err := js.GetMsg(Stream, ack.Sequence); err != nil {
		t.Fatalf("message lost when previous keeper retired: %v", err)
	}
}

// Recreating an older generation alongside a newer one must not alter the newer keeper or its message.
func TestOlderKeeperBesideNewerKeepsNewerMessages(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = map[string]string{streamGenerationKey: fmt.Sprint(streamConfigGeneration + 1)}
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	newer := AddressedDurableConfig()
	newer.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration+1)
	newer.FilterSubjects = append(newer.FilterSubjects, "notifications.envoy.future.>")
	if _, err := js.AddConsumer(Stream, &newer); err != nil {
		t.Fatal(err)
	}
	old := AddressedDurableConfig()
	old.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)
	if _, err := js.AddConsumer(Stream, &old); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish("notifications.github.example.repo.pr.7.review", []byte("review"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Retention = nats.InterestPolicy
	if _, err := js.UpdateStream(&cfg); err != nil {
		t.Fatal(err)
	}
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true))...)
	info, err := js.ConsumerInfo(Stream, newer.Durable)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(info.Config.FilterSubjects, "notifications.envoy.future.>") {
		t.Fatalf("newer keeper lost its future filter: %v", info.Config.FilterSubjects)
	}
	if _, err := js.GetMsg(Stream, ack.Sequence); err != nil {
		t.Fatalf("message lost beside old keeper: %v", err)
	}
}

func TestConcurrentSameGenerationKeeperCreatesSucceed(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = stampGeneration(nil)
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	gate := make(chan struct{})
	clients := make(chan *Client, 2)
	failures := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			<-gate
			client, err := ConnectOwningStream(cluster.URLs(), answered(t)...)
			if err != nil {
				failures <- err
				return
			}
			clients <- client
		})
	}
	close(gate)
	wg.Wait()
	close(clients)
	close(failures)
	for client := range clients {
		t.Cleanup(client.Close)
	}
	for err := range failures {
		t.Errorf("start: %v", err)
	}
	if t.Failed() {
		return
	}
	if _, err := js.ConsumerInfo(Stream, fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)); err != nil {
		t.Fatalf("generation keeper: %v", err)
	}
}

func TestExistingKeeperWithDifferentFiltersIsNotUpdated(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = stampGeneration(nil)
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	keeper := AddressedDurableConfig()
	keeper.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)
	keeper.FilterSubjects = slices.DeleteFunc(keeper.FilterSubjects, func(s string) bool { return s == "notifications.dispatch.>" })
	if _, err := js.AddConsumer(Stream, &keeper); err != nil {
		t.Fatal(err)
	}
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true))...)
	info, err := js.ConsumerInfo(Stream, keeper.Durable)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(info.Config.FilterSubjects, "notifications.dispatch.>") {
		t.Fatal("a different existing keeper was updated")
	}
	if got := readStream(t, js, Stream).Config.Retention; got != nats.LimitsPolicy {
		t.Fatalf("retention = %s; want limits after differing keeper was refused", got)
	}
}
