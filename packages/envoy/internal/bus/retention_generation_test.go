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

// interestStream is the stream interestStreamOfGeneration creates: stamped with generation, at
// replicas copies, carrying subjects.
type interestStream struct {
	generation, replicas int
	subjects             []string
}

// interestStreamOfGeneration creates the stream as settings says, publishes one message on each of
// four non-CI subjects, and switches the stream to interest retention once each durable of
// durables exists, so those messages are held only by those durables.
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

// thisGeneration is a stream this build stamped, at one copy.
var thisGeneration = interestStream{generation: streamConfigGeneration, replicas: 1, subjects: streamCarriedSubjects}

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
// the lower one held stays stored, on a stream of one copy and of three.
func TestAStartCreatesItsRetentionDurableBeforeItDeletesTheLower(t *testing.T) {
	t.Parallel()
	for _, replicas := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d copies", replicas), func(t *testing.T) {
			t.Parallel()
			cluster, js := startClusterJetStream(t)
			settings := thisGeneration
			settings.replicas = replicas
			stored := interestStreamOfGeneration(t, js, settings, lowerRetentionDurable())
			startOnCluster(t, cluster, answered(t, WithReplicas(replicas), withRetentionDurable(), WithInterestRetention(true))...)
			// docs/testing/a-request-after-a-delete-on-a-cluster.md: the start deleted the lower
			// durable read below.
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
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
	cluster.AwaitMetaApplied(t)
	info, err := js.ConsumerInfo(Stream, reader)
	if err != nil || info.AckFloor.Stream != stored[0] {
		t.Fatalf("reader after migration: %+v, %v; want acknowledged stream sequence %d", info, err, stored[0])
	}
	requireStored(t, js, stored)
	for _, row := range []struct {
		subject string
		kept    bool
	}{
		{"notifications.github.example.repo.stream.7.read", true},
		{"notifications.github.example.repo.ci.workflow_job.completed", false},
	} {
		ack, err := js.Publish(row.subject, []byte(row.subject))
		if err != nil {
			t.Fatal(err)
		}
		_, err = js.GetMsg(Stream, ack.Sequence)
		if row.kept && err != nil || !row.kept && !errors.Is(err, nats.ErrMsgNotFound) {
			t.Errorf("%s at %d: retained=%t, read error %v; want retained=%t", row.subject, ack.Sequence, err == nil, err, row.kept)
		}
	}
	if _, err := js.ConsumerInfo(Stream, old.Durable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Errorf("older retention durable read: %v; want not found", err)
	}
}

// A start on an interest stream a lower generation stamped creates its retention durable before
// it writes the stream, so no message on a subject the write adds arrives while no durable covers
// it. The row reads the order of the start's JetStream requests off the hub, and stores a message
// on the added subject after the start.
func TestAStartCreatesItsRetentionDurableBeforeItWritesTheStream(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	const added = "notifications.whatsapp.>"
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
	if err := sniffer.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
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
	ack, err := js.Publish("notifications.whatsapp.chat.message", []byte("added"))
	if err != nil {
		t.Fatal(err)
	}
	requireStored(t, js, append(stored, ack.Sequence))
}

// An older pod that creates its lower durable again during a roll changes no stored message, and
// the next start of the newer build deletes it.
func TestALowerRetentionDurableMadeAgainIsDeletedAtTheNextStart(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	stored := interestStreamOfGeneration(t, js, thisGeneration, RetentionDurableConfig())
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
	lower := lowerRetentionDurable()
	if _, err := js.AddConsumer(Stream, &lower); err != nil {
		t.Fatalf("the older pod's create: %v", err)
	}
	requireStored(t, js, stored)
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
	// docs/testing/a-request-after-a-delete-on-a-cluster.md: the start deleted the durable read below.
	cluster.AwaitMetaApplied(t)
	if _, err := js.ConsumerInfo(Stream, lower.Durable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("the lower retention durable after the next start: %v; want it deleted", err)
	}
	requireStored(t, js, stored)
}

// A lower durable with a filter outside this build's is left in place and named at WARN: one that
// keeps CI copies, and one with no filter, which keeps every subject.
func TestALowerRetentionDurableThatKeepsMoreIsLeftWithAWarning(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		filters func([]string) []string
	}{
		{"a filter outside this build's", func(filters []string) []string { return append(filters, "notifications.github.*.*.ci.>") }},
		{"no filter", func([]string) []string { return nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster, js := startClusterJetStream(t)
			lower := lowerRetentionDurable()
			lower.FilterSubjects = row.filters(lower.FilterSubjects)
			stored := interestStreamOfGeneration(t, js, thisGeneration, lower)
			logs := captureLogs()
			startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true), WithLogger(logs.logger))...)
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

// A build on a stream a newer generation stamped creates and deletes no retention durable: the
// newer durable keeps its filters and every message it holds.
func TestAnOlderBuildBesideANewerChangesNothingTheNewerHolds(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	newer := RetentionDurableConfig()
	newer.Durable = fmt.Sprintf("keep-to-max-age-g%d", streamConfigGeneration+1)
	newer.FilterSubjects = append(newer.FilterSubjects, "notifications.envoy.future.>")
	settings := thisGeneration
	settings.generation = streamConfigGeneration + 1
	stored := interestStreamOfGeneration(t, js, settings, newer)
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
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

// twoStartsBound is how long each of two concurrent starts of one build may take. A start alone
// takes about 2 s on a loaded test node; a start that waits for a reply the server never sends
// waits for its start guard, minutes.
const twoStartsBound = 15 * time.Second

// Two starts of one build that create the durable together both succeed within twoStartsBound,
// and neither takes the other's durable for one of another configuration. The clients log to the
// test's output as well as to the capture, and a start still running at the bound has every
// goroutine's stack written to the output, so a failure shows where it waits.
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
		wg.Go(func() {
			<-gate
			began := time.Now()
			client, err := ConnectOwningStream(cluster.URLs(), answered(t, withRetentionDurable(), WithLogger(logger))...)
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

// A durable of this build's name with other filters is neither updated nor taken for this build's:
// the stream stays at limits retention, and the start logs it once at ERROR.
func TestADifferingRetentionDurableIsNotUpdatedAndBlocksTheSwitch(t *testing.T) {
	t.Parallel()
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
	logs := captureLogs()
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true), WithLogger(logs.logger))...)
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

// A subject added to the stream by hand, which no retention durable covers, keeps the stream at
// limits retention, with one WARN that names it: under interest retention each message on it would
// be removed as it is stored. Once a lower generation's durable still on the stream covers it, the
// next start switches.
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
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true), WithLogger(logs.logger))...)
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
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.InterestPolicy {
		t.Fatalf("retention = %s once %s covers %s; want interest", got, lower.Durable, added)
	}
}
