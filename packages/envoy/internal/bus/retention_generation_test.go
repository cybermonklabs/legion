package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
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
			startOnCluster(t, cluster, answered(t, WithReplicas(replicas), withRetentionDurable(), WithInterestRetention(true))...)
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
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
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
	if err := sniffer.FlushWithContext(testnats.Context(t)); err != nil {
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

const tapEnd = "test.tap.end"

func tapJetStreamRequests(t *testing.T, uri string) <-chan *nats.Msg {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	tapped := make(chan *nats.Msg, 1024)
	for _, subject := range []string{"$JS.API.>", tapEnd} {
		if _, err := conn.ChanSubscribe(subject, tapped); err != nil {
			t.Fatalf("tap %s: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the tap's subscriptions: %v", err)
	}
	return tapped
}

func tappedRequestsOf(t *testing.T, tapped <-chan *nats.Msg, conns []*nats.Conn) [][]string {
	t.Helper()
	of := map[string]int{}
	for i, conn := range conns {
		inbox := conn.NewRespInbox()
		of[responsePrefix(inbox)] = i
		if err := conn.PublishRequest(tapEnd, inbox, nil); err != nil {
			t.Fatalf("send the end of a start's requests: %v", err)
		}
	}
	sent := make([][]string, len(conns))
	ended := make([]bool, len(conns))
	for left := len(conns); left > 0; {
		msg := testwait.Receive(t, "the tap to see each start's end of its requests", tapped)
		i, ok := of[responsePrefix(msg.Reply)]
		switch {
		case !ok:
			t.Fatalf("the tap saw %s with reply %q, which neither start's response prefix names", msg.Subject, msg.Reply)
		case ended[i]:
		case msg.Subject == tapEnd:
			ended[i] = true
			left--
		default:
			sent[i] = append(sent[i], msg.Subject)
		}
	}
	return sent
}

func responsePrefix(reply string) string {
	if i := strings.LastIndexByte(reply, '.'); i >= 0 {
		return reply[:i]
	}
	return reply
}

func pausesUnder(t *testing.T, c clock.Clock) *atomic.Int64 {
	var pauses atomic.Int64
	taken := func(ctx context.Context) {
		if waitClockOf(ctx) == c {
			pauses.Add(1)
		}
	}
	pauseTaken.Store(&taken)
	t.Cleanup(func() { pauseTaken.Store(nil) })
	return &pauses
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets pauseTaken, which every pause in the package calls.
func TestTwoStartsOfOneBuildBothCreateItsRetentionDurable(t *testing.T) {
	cluster, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Metadata = stampGeneration(nil)
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs()
	logger := slog.New(slog.NewMultiHandler(logs.logger.Handler(), slog.NewTextHandler(os.Stderr, nil)))
	urls := cluster.URLs()
	held := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	dialClock := clocktest.New(time.Now())
	tapped := tapJetStreamRequests(t, urls[0])
	pauses := pausesUnder(t, held)
	var wg sync.WaitGroup
	gate := make(chan struct{})
	clients := make(chan *Client, 2)
	failures := make(chan error, 2)
	for range 2 {
		options := answered(t, withRetentionDurable(), WithLogger(logger), WithClock(held), WithDialClock(dialClock),
			WithKeepClock(clocktest.New(time.Now())), WithStreamSubjectsRefresh(untilGiveUp(t)), handshakesUntilTheGiveUp(t), WithRequestWait(untilGiveUp(t)))
		wg.Go(func() {
			<-gate
			client, err := ConnectOwningStream(urls, options...)
			if err != nil {
				failures <- err
				return
			}
			clients <- client
		})
	}
	close(gate)
	returned := runCall(func() (struct{}, error) {
		wg.Wait()
		return struct{}{}, nil
	})
	if armed := testwait.Until(t, "both starts to return, or one to wait on the dial clock for a try after its first", func() ([]time.Time, bool) {
		if returned.ended() {
			return nil, true
		}
		armed := dialClock.Armed()
		return armed, len(armed) > 0
	}); len(armed) > 0 {
		t.Fatalf("a start's first try failed: it waits on the dial clock, which nothing moves, for its next (armed: %v)", armed)
	}
	close(clients)
	close(failures)
	var conns []*nats.Conn
	for client := range clients {
		t.Cleanup(client.Close)
		conn := client.Connection()
		conns = append(conns, conn)
		if got := conn.ConnectedUrl(); got != urls[0] {
			t.Errorf("a start connected to %s, want %s: its dial to the first server failed and its try went on to the next", got, urls[0])
		}
		if n := conn.Stats().Reconnects; n != 0 {
			t.Errorf("a start's connection reconnected %d times, want none: a start that lost its connection waits out nats.go's reconnect wait", n)
		}
	}
	for err := range failures {
		t.Errorf("start: %v", err)
	}
	if t.Failed() {
		return
	}
	want := []string{
		jsAPI("STREAM.INFO", Stream),
		jsAPI("CONSUMER.CREATE", Stream, RetentionDurable),
		jsAPI("STREAM.INFO", Stream),
		jsAPI("STREAM.INFO", Stream),
		jsAPI("CONSUMER.INFO", Stream, RetentionDurable),
	}
	for generation := 1; generation < streamConfigGeneration; generation++ {
		want = append(want, jsAPI("CONSUMER.INFO", Stream, retentionDurableName(generation)))
	}
	update := jsAPI("STREAM.UPDATE", Stream)
	updated := slices.Insert(slices.Clone(want), 3, update)
	updates := 0
	for _, sent := range tappedRequestsOf(t, tapped, conns) {
		switch {
		case slices.Equal(sent, updated):
			updates++
		case !slices.Equal(sent, want):
			t.Errorf("a start sent the JetStream API\n%s\nwant\n%s\nor that with %s after the third", strings.Join(sent, "\n"), strings.Join(want, "\n"), update)
		}
	}
	if updates == 0 {
		t.Errorf("neither start sent %s, want one at least: the stream had no ID, so the start that read it first writes one", update)
	}
	if n := pauses.Load(); n != 0 {
		t.Errorf("the starts took %d wall-clock pauses, want none: a pause follows only a request sent again or an answer that said not yet", n)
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
