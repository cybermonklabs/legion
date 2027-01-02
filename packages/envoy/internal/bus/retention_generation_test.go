package bus

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type interestStream struct {
	generation, replicas int
	subjects             []string
}

func interestStreamOfGeneration(t *testing.T, js nats.JetStreamContext, settings interestStream, durables ...nats.ConsumerConfig) []uint64 {
	t.Helper()
	cfg := *streamCfg
	cfg.Replicas = settings.replicas
	cfg.Subjects = settings.subjects
	cfg.Metadata = map[string]string{streamGenerationKey: fmt.Sprint(settings.generation)}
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

func startHoldingRetention(t *testing.T, cluster *testnats.Cluster, options ...ConnectOption) *Client {
	t.Helper()
	client := startOnCluster(t, cluster, options...)
	client.HoldRetention()
	return client
}

var thisGeneration = interestStream{generation: streamConfigGeneration, replicas: 1, subjects: streamCarriedSubjects}

func requireStored(t *testing.T, js nats.JetStreamContext, stored []uint64) {
	t.Helper()
	for _, seq := range stored {
		if _, err := js.GetMsg(Stream, seq); err != nil {
			t.Fatalf("stored message %d: %v", seq, err)
		}
	}
}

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

func TestAStartCreatesItsRetentionDurableBeforeItDeletesTheLower(t *testing.T) {
	t.Parallel()
	for _, replicas := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d copies", replicas), func(t *testing.T) {
			t.Parallel()
			cluster, js := startClusterJetStream(t)
			settings := thisGeneration
			settings.replicas = replicas
			stored := interestStreamOfGeneration(t, js, settings, lowerRetentionDurable())
			startHoldingRetention(t, cluster, answered(t, WithReplicas(replicas), WithInterestRetention(true))...)
			cluster.AwaitMetaApplied(t)
			own := fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)
			if _, err := js.ConsumerInfo(Stream, own); err != nil {
				t.Fatalf("this generation's retention durable %s: %v", own, err)
			}
			if _, err := js.ConsumerInfo(Stream, lowerRetentionDurable().Durable); !errors.Is(err, nats.ErrConsumerNotFound) {
				t.Fatalf("the lower retention durable after the start: %v; want it deleted", err)
			}
			requireStored(t, js, stored)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEventStreamsRetentionUpgradeKeepsBacklogAndTheReaderFloor(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	settings := thisGeneration
	settings.generation = 6
	old := lowerRetentionDurable()
	old.Durable = "keep-to-max-age-g6"
	const pr = "notifications.github.example.repo.pr.>"
	const reader = "event-stream-retention-reader"
	stored := interestStreamOfGeneration(t, js, settings, old, nats.ConsumerConfig{
		Durable: reader, FilterSubject: pr, AckPolicy: nats.AckExplicitPolicy,
	})
	sub, err := js.PullSubscribe(pr, reader, nats.Bind(Stream, reader))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	msgs, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	if err := msgs[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	startHoldingRetention(t, cluster, answered(t, WithInterestRetention(true))...)
	cluster.AwaitMetaApplied(t)
	info, err := js.ConsumerInfo(Stream, reader)
	if err != nil || info.AckFloor.Stream != stored[0] {
		t.Fatalf("reader after migration: %+v, %v; want acknowledged stream sequence %d", info, err, stored[0])
	}
	requireStored(t, js, stored)
	for _, subject := range []string{
		"notifications.github.example.repo.stream.7.read",
		"notifications.github.example.repo.ci.workflow_job.completed",
		"notifications.github.example.repo.ci.receipt",
	} {
		ack, err := js.Publish(subject, []byte(subject))
		if err != nil {
			t.Fatal(err)
		}
		_, err = js.GetMsg(Stream, ack.Sequence)
		if err != nil {
			t.Errorf("%s at %d does not survive the retention upgrade: %v", subject, ack.Sequence, err)
		}
	}
	if _, err := js.ConsumerInfo(Stream, old.Durable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Errorf("older retention durable read: %v; want not found", err)
	}
}

func TestReadinessRetentionKeepsReadinessAfterDispatchAcknowledges(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.example.repo.readiness"
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("keeper=%v", keep), func(t *testing.T) {
			_, js := startClusterJetStream(t)
			cfg := *streamCfg
			cfg.Retention = nats.InterestPolicy
			cfg.Replicas = 1
			if _, err := js.AddStream(&cfg); err != nil {
				t.Fatal(err)
			}
			durable := RetentionDurableConfig()
			if !keep {
				durable.FilterSubjects = slices.DeleteFunc(durable.FilterSubjects, func(filter string) bool {
					return strings.HasPrefix(filter, "notifications.github.")
				})
			}
			if _, err := js.AddConsumer(Stream, &durable); err != nil {
				t.Fatal(err)
			}
			sub, err := js.PullSubscribe(subject, DispatchDeliveryDurable, nats.BindStream(Stream), nats.ManualAck())
			if err != nil {
				t.Fatal(err)
			}
			ack, err := js.Publish(subject, []byte(subject))
			if err != nil {
				t.Fatal(err)
			}
			msgs, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			if err := msgs[0].AckSync(); err != nil {
				t.Fatal(err)
			}
			if keep {
				requireStored(t, js, []uint64{ack.Sequence})
				return
			}
			if _, err := js.GetMsg(Stream, ack.Sequence); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("readiness without retention interest after acknowledgement: %v, want message not found", err)
			}
		})
	}
}

func TestAStartCreatesItsRetentionDurableBeforeItWritesTheStream(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	added := PrivateLegionWakeSubjects()
	older := interestStream{
		generation: streamConfigGeneration - 1,
		replicas:   1,
		subjects:   slices.DeleteFunc(slices.Clone(streamCarriedSubjects), func(s string) bool { return s == added }),
	}
	stored := interestStreamOfGeneration(t, js, older, lowerRetentionDurable())
	sniffer := testnats.Connect(t, cluster.URLs()[0])
	requests := make(chan *nats.Msg, 256)
	for _, subject := range []string{"$JS.API.STREAM.UPDATE." + Stream, "$JS.API.CONSUMER.CREATE." + Stream + ".>"} {
		if _, err := sniffer.ChanSubscribe(subject, requests); err != nil {
			t.Fatal(err)
		}
	}
	if err := sniffer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	startHoldingRetention(t, cluster, answered(t, WithInterestRetention(true))...)
	createDurable := "$JS.API.CONSUMER.CREATE." + Stream + "." + RetentionDurable
	var order []string
	testwait.Until(t, "the start's durable create and stream update on the hub", func() ([]string, bool) {
		for {
			select {
			case msg := <-requests:
				order = append(order, msg.Subject)
				continue
			default:
			}
			break
		}
		return order, slices.Contains(order, createDurable) && slices.ContainsFunc(order, func(s string) bool { return strings.HasPrefix(s, "$JS.API.STREAM.UPDATE.") })
	})
	created := slices.Index(order, createDurable)
	updated := slices.IndexFunc(order, func(s string) bool { return strings.HasPrefix(s, "$JS.API.STREAM.UPDATE.") })
	if created > updated {
		t.Fatalf("requests %v: the stream was written before %s was created", order, RetentionDurable)
	}
	ack, err := js.Publish("private.PUB.notifications.legion.wake", []byte("added"))
	if err != nil {
		t.Fatal(err)
	}
	requireStored(t, js, append(stored, ack.Sequence))
}

// TestAGatedStartLeavesTheGenerationToTheRetentionDurable holds that a start with the controller
// delivery gate on (ControllerDeliveryGateEnvVar), over an interest-retention stream of a lower
// generation before this generation's retention durable (RetentionDurable) exists, turns allow_atomic
// on and leaves the stream's generation and subjects as they were, with no retention durable made;
// the step that takes the retention durable on (HoldRetention) then makes the durable and raises the
// stream to this generation with allow_atomic kept. A stream stamped with this generation before its
// durable exists is no longer left to the durable, so the next write adds a subject no durable keeps.
func TestAGatedStartLeavesTheGenerationToTheRetentionDurable(t *testing.T) {
	t.Parallel()
	wake := PrivateLegionWakeSubjects()
	for _, row := range []struct {
		name     string
		settings interestStream
	}{
		{name: "main's generation 11", settings: interestStream{generation: 11, replicas: 1, subjects: streamCarriedSubjects}},
		{name: "generation 10 without the wake subject", settings: interestStream{generation: 10, replicas: 1,
			subjects: slices.DeleteFunc(slices.Clone(streamCarriedSubjects), func(subject string) bool { return subject == wake })}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url, conn, js := ownServer(t)
			lower := lowerRetentionDurable()
			lower.Durable = RetentionDurableName(row.settings.generation)
			stored := interestStreamOfGeneration(t, js, row.settings, lower)
			_, held := heldKeeper()
			client := startOwning(t, url, held, controllerDeliveryGateOn(), WithInterestRetention(true))
			got := servedConfig(t, conn)
			if !got.AllowAtomicPublish || got.Metadata[controllerDeliveryAtomicMetadata] != "1" {
				t.Fatalf("after the gated start the stream serves allow_atomic %t with the atomic mark %q, want it on and the mark 1",
					got.AllowAtomicPublish, got.Metadata[controllerDeliveryAtomicMetadata])
			}
			if generation := MetadataGeneration(got.Metadata, streamGenerationKey); generation != row.settings.generation {
				t.Fatalf("after the gated start the stream is generation %d, want %d until %s exists", generation, row.settings.generation, RetentionDurable)
			}
			if want := slices.Sorted(slices.Values(row.settings.subjects)); !slices.Equal(slices.Sorted(slices.Values(got.Subjects)), want) {
				t.Fatalf("after the gated start the stream carries %v, want %v until %s exists", got.Subjects, want, RetentionDurable)
			}
			if _, err := js.ConsumerInfo(Stream, RetentionDurable); !errors.Is(err, nats.ErrConsumerNotFound) {
				t.Fatalf("after the gated start the retention durable %s reads %v, want it absent", RetentionDurable, err)
			}
			client.HoldRetention()
			if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
				t.Fatalf("after the retention step the retention durable %s: %v", RetentionDurable, err)
			}
			got = servedConfig(t, conn)
			if generation := MetadataGeneration(got.Metadata, streamGenerationKey); generation != streamConfigGeneration || !got.AllowAtomicPublish {
				t.Fatalf("after the retention step the stream is generation %d with allow_atomic %t, want %d and on", generation, got.AllowAtomicPublish, streamConfigGeneration)
			}
			if want := slices.Sorted(slices.Values(streamCarriedSubjects)); !slices.Equal(slices.Sorted(slices.Values(got.Subjects)), want) {
				t.Fatalf("after the retention step the stream carries %v, want %v", got.Subjects, want)
			}
			requireStored(t, js, stored)
		})
	}
}

func TestALowerRetentionDurableMadeAgainIsDeletedAtTheNextStart(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	stored := interestStreamOfGeneration(t, js, thisGeneration, RetentionDurableConfig())
	startHoldingRetention(t, cluster, answered(t, WithInterestRetention(true))...)
	lower := lowerRetentionDurable()
	if _, err := js.AddConsumer(Stream, &lower); err != nil {
		t.Fatalf("the older pod's create: %v", err)
	}
	requireStored(t, js, stored)
	startHoldingRetention(t, cluster, answered(t, WithInterestRetention(true))...)
	cluster.AwaitMetaApplied(t)
	if _, err := js.ConsumerInfo(Stream, lower.Durable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("the lower retention durable after the next start: %v; want it deleted", err)
	}
	requireStored(t, js, stored)
}

// If this test fails because it is brittle, delete it.
func TestALowerRetentionDurableThatKeepsMoreIsLeftWithAWarning(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		filters func([]string) []string
	}{
		{"a filter outside this build's", func(filters []string) []string { return append(filters, "notifications.future.>") }},
		{"no filter", func([]string) []string { return nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster, js := startClusterJetStream(t)
			lower := lowerRetentionDurable()
			lower.FilterSubjects = row.filters(lower.FilterSubjects)
			settings := thisGeneration
			settings.subjects = append(slices.Clone(settings.subjects), "notifications.future.>")
			stored := interestStreamOfGeneration(t, js, settings, lower)
			logs := captureLogs()
			startHoldingRetention(t, cluster, answered(t, WithInterestRetention(true), WithLogger(logs.logger))...)
			if _, err := js.ConsumerInfo(Stream, lower.Durable); err != nil {
				t.Fatalf("the lower retention durable that keeps more: %v; want it left in place", err)
			}
			records := logs.recordsWithMsg(t, "envoy nats older retention durable left in place: it keeps subjects this generation's does not")
			if len(records) != 1 || records[0]["level"] != "WARN" || records[0]["durable"] != lower.Durable {
				t.Fatalf("records = %v; want one WARN naming %s", records, lower.Durable)
			}
			requireStored(t, js, stored)
		})
	}
}

func TestAnOlderBuildBesideANewerChangesNothingTheNewerHolds(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	newer := RetentionDurableConfig()
	newer.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration+1)
	newer.FilterSubjects = append(newer.FilterSubjects, "notifications.envoy.future.>")
	settings := thisGeneration
	settings.generation = streamConfigGeneration + 1
	stored := interestStreamOfGeneration(t, js, settings, newer)
	startHoldingRetention(t, cluster, answered(t, WithInterestRetention(true))...)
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

const twoStartsBound = 15 * time.Second

// If this test fails because it is brittle, delete it.
func TestTwoStartsOfOneBuildBothCreateItsRetentionDurable(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = stampGeneration(nil)
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs()
	logger := slog.New(slog.NewMultiHandler(logs.logger.Handler(), slog.NewTextHandler(os.Stderr, nil)))
	var wg sync.WaitGroup
	gate := make(chan struct{})
	clients := make(chan *Client, 2)
	failures := make(chan error, 2)
	took := make(chan time.Duration, 2)
	watchdog := time.AfterFunc(twoStartsBound, func() {
		fmt.Fprintf(os.Stderr, "%s: a start is still running after %s; every goroutine:\n", t.Name(), twoStartsBound)
		_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
	})
	defer watchdog.Stop()
	for range 2 {
		options := answered(t, WithLogger(logger))
		wg.Go(func() {
			<-gate
			began := time.Now()
			client, err := ConnectOwningStream(cluster.URLs(), options...)
			if err == nil {
				client.HoldRetention()
			}
			took <- time.Since(began)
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
	close(took)
	for client := range clients {
		t.Cleanup(client.Close)
	}
	for err := range failures {
		t.Errorf("start: %v", err)
	}
	for d := range took {
		if d > twoStartsBound {
			t.Errorf("a start took %s; want each within %s", d, twoStartsBound)
		}
	}
	if t.Failed() {
		return
	}
	if _, err := js.ConsumerInfo(Stream, fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)); err != nil {
		t.Fatalf("this generation's retention durable: %v", err)
	}
	if records := logs.recordsWithMsg(t, "envoy nats retention durable differs from this build; the stream's retention is left as it is"); len(records) != 0 {
		t.Fatalf("records = %v; want no start to take the durable for another configuration", records)
	}
}

// If this test fails because it is brittle, delete it.
func TestADifferingRetentionDurableIsNotUpdatedAndBlocksTheSwitch(t *testing.T) {
	t.Parallel()
	for _, row := range clocksOfAStart {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireDifferingRetentionDurableKept(t, row.stands, row.options(t)...)
		})
	}
}

func requireDifferingRetentionDurableKept(t *testing.T, clockStands bool, options ...ConnectOption) {
	t.Helper()
	cluster, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = stampGeneration(nil)
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	durable := RetentionDurableConfig()
	durable.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration)
	durable.FilterSubjects = slices.DeleteFunc(durable.FilterSubjects, func(s string) bool { return s == "notifications.dispatch.>" })
	if _, err := js.AddConsumer(Stream, &durable); err != nil {
		t.Fatal(err)
	}
	creates := testnats.StartUnansweredRelayOn(t, cluster.URLs()[0], jsAPI("CONSUMER.CREATE", Stream, RetentionDurable))
	logs := captureLogs()
	options = append(options, WithInterestRetention(true), WithLogger(logs.logger))
	started := runCall(func() (*Client, error) { return ConnectOwningStream([]string{creates.URL()}, options...) })
	client, err := started.await(t, "the start beside the differing durable to end")
	if err != nil {
		t.Fatalf("start beside the differing durable: %v", err)
	}
	t.Cleanup(client.Close)
	testwait.Returns(t, "holding retention beside the differing durable", client.HoldRetention)
	if sent := creates.Sent(); sent < 2 || clockStands && sent != 2 {
		t.Fatalf("creates sent = %d, want 2: one in each of the start's two steps, and none after a refusal", sent)
	}
	info, err := js.ConsumerInfo(Stream, durable.Durable)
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
	if len(records) != 1 || records[0]["level"] != "ERROR" {
		t.Fatalf("records = %v; want one ERROR", records)
	}
}

// If this test fails because it is brittle, delete it.
func TestAStreamWithASubjectNoRetentionDurableCoversIsNotSwitched(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	const added = "notifications.handmade.>"
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = stampGeneration(nil)
	cfg.Subjects = append(slices.Clone(cfg.Subjects), added)
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs()
	startHoldingRetention(t, cluster, answered(t, WithInterestRetention(true), WithLogger(logs.logger))...)
	info := readStream(t, js, Stream)
	if info.Config.Retention != nats.LimitsPolicy || !slices.Contains(info.Config.Subjects, added) {
		t.Fatalf("retention %s, subjects %v; want limits with %s still carried", info.Config.Retention, info.Config.Subjects, added)
	}
	records := logs.recordsWithMsg(t, "envoy nats stream retention not switched: no retention durable covers these subjects of the stream")
	if len(records) != 1 || records[0]["level"] != "WARN" || fmt.Sprint(records[0]["uncovered"]) != "["+added+"]" {
		t.Fatalf("records = %v; want one WARN naming only %s", records, added)
	}
	lower := lowerRetentionDurable()
	lower.FilterSubjects = append(lower.FilterSubjects, added)
	if _, err := js.AddConsumer(Stream, &lower); err != nil {
		t.Fatal(err)
	}
	startHoldingRetention(t, cluster, answered(t, WithInterestRetention(true))...)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.InterestPolicy {
		t.Fatalf("retention = %s once %s covers %s; want interest", got, lower.Durable, added)
	}
}
