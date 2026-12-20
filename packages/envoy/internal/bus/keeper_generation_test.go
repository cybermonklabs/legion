package bus

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
)

// interestStreamOfGeneration creates the stream at one copy, stamped with generation, publishes one
// message on each non-CI subject, and switches the stream to interest retention once each durable
// of durables exists, so those messages are held only by those durables.
func interestStreamOfGeneration(t *testing.T, js nats.JetStreamContext, generation int, durables ...nats.ConsumerConfig) []uint64 {
	t.Helper()
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = map[string]string{streamGenerationKey: fmt.Sprint(generation)}
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	for _, durable := range durables {
		if _, err := js.AddConsumer(Stream, &durable); err != nil {
			t.Fatalf("create %s: %v", durable.Durable, err)
		}
	}
	var stored []uint64
	for _, subject := range []string{
		"notifications.github.example.repo.pr.7.review",
		"notifications.agent.ses_stopped",
		"notifications.team.reviewers",
		"notifications.legion.example.agents.handoff",
	} {
		ack, err := js.Publish(subject, []byte(subject))
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, ack.Sequence)
	}
	cfg.Retention = nats.InterestPolicy
	if _, err := js.UpdateStream(&cfg); err != nil {
		t.Fatalf("switch the test stream to interest: %v", err)
	}
	requireStored(t, js, stored)
	return stored
}

func requireStored(t *testing.T, js nats.JetStreamContext, stored []uint64) {
	t.Helper()
	for _, seq := range stored {
		if _, err := js.GetMsg(Stream, seq); err != nil {
			t.Fatalf("stored message %d: %v", seq, err)
		}
	}
}

// lowerRetentionDurable is a retention durable of the generation before this build's, over the
// subjects of the messages interestStreamOfGeneration publishes, each of which lies inside one of
// this build's filters. Its filters are written out here rather than taken from this build's, so a
// build whose own filters no longer cover them fails the tests that delete it.
func lowerRetentionDurable() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable: fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration-1),
		FilterSubjects: []string{
			"notifications.agent.>",
			"notifications.github.*.*.pr.>",
			"notifications.team.>",
			"notifications.legion.>",
		},
		AckPolicy:     nats.AckExplicitPolicy,
		MaxDeliver:    -1,
		DeliverPolicy: nats.DeliverAllPolicy,
	}
}

// A start creates its generation's durable, then deletes the lower generation's, and every message
// the lower one held stays stored.
func TestAStartCreatesItsRetentionDurableBeforeItDeletesTheLower(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	stored := interestStreamOfGeneration(t, js, streamConfigGeneration, lowerRetentionDurable())
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true))...)
	own := fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)
	if _, err := js.ConsumerInfo(Stream, own); err != nil {
		t.Fatalf("this generation's retention durable %s: %v", own, err)
	}
	if _, err := js.ConsumerInfo(Stream, lowerRetentionDurable().Durable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("the lower retention durable after the start: %v; want it deleted", err)
	}
	requireStored(t, js, stored)
}

// An older pod that creates its lower durable again during a roll changes no stored message, and
// the next start of the newer build deletes it.
func TestALowerRetentionDurableMadeAgainIsDeletedAtTheNextStart(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	stored := interestStreamOfGeneration(t, js, streamConfigGeneration, RetentionDurableConfig())
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true))...)
	lower := lowerRetentionDurable()
	if _, err := js.AddConsumer(Stream, &lower); err != nil {
		t.Fatalf("the older pod's create: %v", err)
	}
	requireStored(t, js, stored)
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true))...)
	if _, err := js.ConsumerInfo(Stream, lower.Durable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("the lower retention durable after the next start: %v; want it deleted", err)
	}
	requireStored(t, js, stored)
}

// A lower durable with a filter outside this build's is left in place and named at WARN.
func TestALowerRetentionDurableThatKeepsMoreIsLeftWithAWarning(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	lower := lowerRetentionDurable()
	lower.FilterSubjects = append(lower.FilterSubjects, "notifications.github.*.*.ci.>")
	stored := interestStreamOfGeneration(t, js, streamConfigGeneration, lower)
	logs := captureLogs()
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true), WithLogger(logs.logger))...)
	if _, err := js.ConsumerInfo(Stream, lower.Durable); err != nil {
		t.Fatalf("the lower retention durable that keeps CI copies: %v; want it left in place", err)
	}
	records := logs.recordsWithMsg(t, "envoy nats older retention durable left in place: it keeps subjects this generation's does not")
	if len(records) != 1 || records[0]["level"] != "WARN" || records[0]["durable"] != lower.Durable {
		t.Fatalf("records = %v; want one WARN naming %s", records, lower.Durable)
	}
	requireStored(t, js, stored)
}

// A build on a stream a newer generation stamped creates and deletes no retention durable: the
// newer durable keeps its filters and every message it holds.
func TestAnOlderBuildBesideANewerChangesNothingTheNewerHolds(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	newer := RetentionDurableConfig()
	newer.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration+1)
	newer.FilterSubjects = append(newer.FilterSubjects, "notifications.envoy.future.>")
	stored := interestStreamOfGeneration(t, js, streamConfigGeneration+1, newer)
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true))...)
	info, err := js.ConsumerInfo(Stream, newer.Durable)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(info.Config.FilterSubjects, "notifications.envoy.future.>") {
		t.Fatalf("the newer durable's filters are %v; want its future filter kept", info.Config.FilterSubjects)
	}
	if _, err := js.ConsumerInfo(Stream, fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("this build's durable on a newer stream: %v; want none created", err)
	}
	requireStored(t, js, stored)
}

// Two starts of one build that create the durable together both succeed.
func TestTwoStartsOfOneBuildBothCreateItsRetentionDurable(t *testing.T) {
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
		t.Fatalf("this generation's retention durable: %v", err)
	}
}

// A durable of this build's name with other filters is neither updated nor taken for this build's:
// the stream stays at limits retention and the start logs it at ERROR.
func TestADifferingRetentionDurableIsNotUpdatedAndBlocksTheSwitch(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = stampGeneration(nil)
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	keeper := RetentionDurableConfig()
	keeper.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)
	keeper.FilterSubjects = slices.DeleteFunc(keeper.FilterSubjects, func(s string) bool { return s == "notifications.dispatch.>" })
	if _, err := js.AddConsumer(Stream, &keeper); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs()
	startOnCluster(t, cluster, answered(t, WithInterestRetention(true), WithLogger(logs.logger))...)
	info, err := js.ConsumerInfo(Stream, keeper.Durable)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(info.Config.FilterSubjects, "notifications.dispatch.>") {
		t.Fatal("a differing retention durable was updated")
	}
	if got := readStream(t, js, Stream).Config.Retention; got != nats.LimitsPolicy {
		t.Fatalf("retention = %s; want limits while the durable differs", got)
	}
	records := logs.recordsWithMsg(t, "envoy nats retention durable differs from this build; the stream's retention is left as it is")
	if len(records) == 0 || records[0]["level"] != "ERROR" {
		t.Fatalf("records = %v; want an ERROR", records)
	}
}
