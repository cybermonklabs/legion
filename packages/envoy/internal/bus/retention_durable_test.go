package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRetentionDurableFiltersAreAcceptedAndOverlappingFiltersAreRefused(t *testing.T) {
	t.Parallel()
	_, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Replicas = 1
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	control := RetentionDurableConfig()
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
	durable := RetentionDurableConfig()
	if _, err := js.AddConsumer(Stream, &durable); err != nil {
		t.Fatalf("create the retention durable: %v", err)
	}
}

func addressedLanesOnly() *nats.ConsumerConfig {
	durable := RetentionDurableConfig()
	durable.FilterSubjects = []string{
		"notifications.agent.>",
		"notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>",
		"notifications.envoy.exceptions.notifications.team.>",
	}
	return &durable
}

func TestTheRetentionDurableKeepsANonCIMessageWhenAConsumerIsDeleted(t *testing.T) {
	t.Parallel()
	full := RetentionDurableConfig()
	for _, row := range []struct {
		name      string
		retention nats.RetentionPolicy
		durable   *nats.ConsumerConfig
		kept      bool
	}{
		{"interest with the retention durable", nats.InterestPolicy, &full, true},
		{"control: limits with no durable", nats.LimitsPolicy, nil, true},
		{"control: interest with no durable", nats.InterestPolicy, nil, false},
		{"control: interest with a durable over the addressed lanes alone", nats.InterestPolicy, addressedLanesOnly(), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster, js := startClusterJetStream(t)
			cfg := *streamCfg
			cfg.Retention = row.retention
			cfg.Replicas = 1
			if _, err := js.AddStream(&cfg); err != nil {
				t.Fatal(err)
			}
			if row.durable != nil {
				if _, err := js.AddConsumer(Stream, row.durable); err != nil {
					t.Fatalf("create the retention durable: %v", err)
				}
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
			cluster.AwaitMetaApplied(t)
			_, err = js.GetMsg(Stream, ack.Sequence)
			if !row.kept {
				if !errors.Is(err, nats.ErrMsgNotFound) {
					t.Fatalf("the review after the delete: %v; want it removed, which shows the control can fail", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("review lost after consumer deletion: %v", err)
			}
			other.DeliverPolicy = nats.DeliverByStartSequencePolicy
			other.OptStartSeq = ack.Sequence
			created, err := js.AddConsumer(Stream, &other)
			if err != nil {
				t.Fatalf("re-create delivery-events at its floor: %v", err)
			}
			var leader string
			if created.Cluster != nil {
				leader = created.Cluster.Leader
			}
			member := cluster.Member(leader)
			if member < 0 {
				t.Fatalf("the re-created delivery-events names leader %q, no member of the cluster", leader)
			}
			reader := cluster.MemberJetStream(t, member)
			sub, err := reader.PullSubscribe("notifications.github.>", other.Durable, nats.Bind(Stream, other.Durable))
			if err != nil {
				t.Fatal(err)
			}
			messages, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
			if err != nil || len(messages) != 1 || messages[0].Subject != "notifications.github.example.repo.pr.7.review" {
				t.Fatalf("delivery-events after re-creation = %v, %v", messages, err)
			}
		})
	}
}

func TestAClientWithoutTheRetentionDurableLeavesALowerInterestStreamAsItIs(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	const added, wide, narrow = "notifications.whatsapp.>", "notifications.legion.>", "notifications.legion.*.state"
	cfg := *streamCfg
	cfg.Replicas = 1
	cfg.Retention = nats.InterestPolicy
	cfg.Subjects = slices.DeleteFunc(slices.Clone(streamCarriedSubjects), func(s string) bool { return s == added || s == wide })
	cfg.Subjects = append(cfg.Subjects, narrow)
	cfg.Metadata = map[string]string{streamGenerationKey: fmt.Sprint(streamConfigGeneration - 1)}
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	client := startOnCluster(t, cluster, answered(t)...)
	info := readStream(t, js, Stream)
	if slices.Contains(info.Config.Subjects, added) || MetadataGeneration(info.Config.Metadata, streamGenerationKey) != streamConfigGeneration-1 {
		t.Fatalf("a client with no retention durable wrote generation %d with subjects %v; want generation %d left as it was",
			MetadataGeneration(info.Config.Metadata, streamGenerationKey), info.Config.Subjects, streamConfigGeneration-1)
	}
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
	client.HoldRetention()
	info = readStream(t, js, Stream)
	if !slices.Contains(info.Config.Subjects, added) || !slices.Contains(info.Config.Subjects, wide) || slices.Contains(info.Config.Subjects, narrow) ||
		MetadataGeneration(info.Config.Metadata, streamGenerationKey) != streamConfigGeneration {
		t.Fatalf("after HoldRetention the stream is generation %d with subjects %v; want generation %d with %s and %s in place of %s",
			MetadataGeneration(info.Config.Metadata, streamGenerationKey), info.Config.Subjects, streamConfigGeneration, added, wide, narrow)
	}
	if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
		t.Fatalf("the retention durable after the raise: %v", err)
	}
	if err := sniffer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	var order []string
	for len(requests) > 0 {
		order = append(order, (<-requests).Subject)
	}
	created := slices.Index(order, "$JS.API.CONSUMER.CREATE."+Stream+"."+RetentionDurable)
	updated := slices.Index(order, "$JS.API.STREAM.UPDATE."+Stream)
	if created < 0 || updated < 0 || created > updated {
		t.Fatalf("requests %v: want the create of %s before the stream's update", order, RetentionDurable)
	}
}

func TestHoldRetentionOverADeletedStreamMakesTheStreamAndItsDurable(t *testing.T) {
	t.Parallel()
	url, _, js := ownServer(t)
	_, held := heldKeeper()
	client := startOwning(t, url, held, WithInterestRetention(true))
	if err := js.DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream under its running client: %v", err)
	}
	client.HoldRetention()
	info := readStream(t, js, Stream)
	if generation := MetadataGeneration(info.Config.Metadata, streamGenerationKey); generation != streamConfigGeneration || info.Config.Retention != nats.InterestPolicy {
		t.Fatalf("HoldRetention made the stream at generation %d with %s retention, want generation %d with %s", generation, info.Config.Retention, streamConfigGeneration, nats.InterestPolicy)
	}
	if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
		t.Fatalf("the retention durable of the stream that HoldRetention made: %v", err)
	}
}

func ownerBeforeItsRetention(t *testing.T, url string, fake *clocktest.Fake) (*Client, *capturedLogs) {
	t.Helper()
	return ownerBeforeItsRetentionWith(t, url, answered(t, WithClock(fake))...)
}

func ownerBeforeItsRetentionWith(t *testing.T, url string, options ...ConnectOption) (*Client, *capturedLogs) {
	t.Helper()
	logs := captureLogs()
	client, err := ConnectOwningStream([]string{url}, append(options, WithReplicas(1), WithName(t.Name()), WithLogger(logs.logger))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(client.Close)
	return client, logs
}

func holdRetention(client *Client) *running[struct{}] {
	return runCall(func() (struct{}, error) { client.HoldRetention(); return struct{}{}, nil })
}

func requireRetentionHeld(t *testing.T, held *running[struct{}], logs *capturedLogs) {
	t.Helper()
	if _, err := held.await(t, "the start to go on once the lost request's limit passed"); err != nil {
		t.Fatal(err)
	}
	for _, gaveUp := range []string{
		"envoy nats retention durable not created before the stream's ensure",
		"envoy nats stream retention not switched; the keeper tries again",
	} {
		if records := logs.recordsWithMsg(t, gaveUp); len(records) != 0 {
			t.Fatalf("a start whose request drew no answer gave up: %v", records)
		}
	}
}

func TestAReadOfTheRetentionDurableThatNoServerAnswersIsSentAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	_, uri := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("CONSUMER.INFO", Stream, RetentionDurable))
	client, logs := ownerBeforeItsRetention(t, relay.URL(), fake)

	relay.Arm(1)
	held := holdRetention(client)
	awaitSent(t, relay, 1, "the start's first read of the retention durable, which the relay drops")
	moveToUnlessEnded(t, fake, start.Add(firstReadLimit), "the lost read's limit", held.ended)
	requireRetentionHeld(t, held, logs)
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("reads sent = %d, want 2: the lost one and the one that answered", sends)
	}
}

func TestACreateOfTheRetentionDurableThatNoServerAnswersIsSentAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	_, uri := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("CONSUMER.CREATE", Stream, RetentionDurable))
	client, logs := ownerBeforeItsRetention(t, relay.URL(), fake)

	relay.Arm(1)
	held := holdRetention(client)
	awaitSent(t, relay, 1, "the start's first create of the retention durable, which the relay drops")
	moveToUnlessEnded(t, fake, start.Add(firstReadLimit), "the lost create's limit", held.ended)
	requireRetentionHeld(t, held, logs)
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want 2: the lost one and the one that answered", sends)
	}
}

func TestACreateOfTheRetentionDurableWhoseAnswerAloneIsLostFindsTheDurableItMade(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	_, uri := testnats.Start(t)
	hold := testnats.StartReplyHold(t, uri)
	client, logs := ownerBeforeItsRetention(t, hold.URL(), fake)
	_, js := setUpJetStream(t, uri)

	lost := hold.Hold(jsAPI("CONSUMER.CREATE", Stream, RetentionDurable))
	held := holdRetention(client)
	testwait.Receive(t, "the first create's answer, which the relay keeps", lost.Withheld())
	hold.Release()
	made, err := js.ConsumerInfo(Stream, RetentionDurable)
	if err != nil {
		t.Fatalf("read the durable that the first create made: %v", err)
	}
	moveToUnlessEnded(t, fake, start.Add(firstReadLimit), "the limit of the create whose answer was lost", held.ended)
	requireRetentionHeld(t, held, logs)
	found, err := js.ConsumerInfo(Stream, RetentionDurable)
	if err != nil {
		t.Fatalf("read the durable after the start: %v", err)
	}
	if !found.Created.Equal(made.Created) {
		t.Fatalf("the durable was made at %s, and again at %s: the second create must find the first one's", made.Created, found.Created)
	}
}

func answerWithoutLeader(t *testing.T, conn *nats.Conn, js nats.JetStreamContext, subject string) {
	t.Helper()
	if _, err := conn.Subscribe(subject, func(asked *nats.Msg) {
		durable := RetentionDurableConfig()
		info, err := js.AddConsumer(Stream, &durable)
		if err != nil {
			t.Errorf("make the retention durable behind its leaderless answer: %v", err)
			return
		}
		info.Cluster = &nats.ClusterInfo{Name: "test"}
		body, err := json.Marshal(info)
		if err != nil {
			t.Errorf("write the leaderless answer: %v", err)
			return
		}
		if err := asked.Respond(body); err != nil {
			t.Errorf("send the leaderless answer: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func TestAClientOnItsDefaultsSendsALostReadOfEachDurableAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		durable string
		start   func(*Client) error
	}{
		{ClickHouseDurable, func(client *Client) error { return client.EnsureClickHouseDurable(context.Background()) }},
		{RetentionDurable, func(client *Client) error { client.HoldRetention(); return nil }},
	} {
		t.Run(row.durable, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			reads := testnats.StartUnansweredRelayOn(t, uri, jsAPI("CONSUMER.INFO", Stream, row.durable))
			client, logs := ownerBeforeItsRetentionWith(t, reads.URL())

			reads.Arm(1)
			began := time.Now()
			requireRetentionHeld(t, runCall(func() (struct{}, error) { return struct{}{}, row.start(client) }), logs)
			if took := time.Since(began); took < firstReadLimit {
				t.Fatalf("the start went on after %s, before the lost read's limit of %s", took, firstReadLimit)
			}
			if sends := reads.Sent(); sends < 2 {
				t.Fatalf("reads sent = %d, want at least 2: the lost one and one that was answered", sends)
			}
		})
	}
}

var clocksOfAStart = []struct {
	name    string
	stands  bool
	options func(t *testing.T) []ConnectOption
}{
	{"on a clock that stands", true, func(t *testing.T) []ConnectOption { return answered(t, WithClock(clocktest.New(time.Now()))) }},
	{"on the client's defaults", false, func(*testing.T) []ConnectOption { return nil }},
}

func TestAStartWaitsForTheLeaderOfTheRetentionDurableItMade(t *testing.T) {
	t.Parallel()
	for _, row := range clocksOfAStart {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireStartWaitsForTheLeader(t, row.options(t)...)
		})
	}
}

func requireStartWaitsForTheLeader(t *testing.T, options ...ConnectOption) {
	t.Helper()
	_, uri := testnats.Start(t)
	creates := testnats.StartUnansweredRelayOn(t, uri, jsAPI("CONSUMER.CREATE", Stream, RetentionDurable))
	reads := testnats.StartUnansweredRelayOn(t, creates.URL(), jsAPI("CONSUMER.INFO", Stream, RetentionDurable))
	client, logs := ownerBeforeItsRetentionWith(t, reads.URL(), options...)
	conn, js := setUpJetStream(t, uri)
	const leaderless = "test.leaderless"
	answerWithoutLeader(t, conn, js, leaderless)

	creates.Misdirect(0, 1<<20, leaderless)
	const leaderlessReads = 5
	reads.Misdirect(0, leaderlessReads, leaderless)
	requireRetentionHeld(t, holdRetention(client), logs)
	if sends := reads.Sent(); sends <= leaderlessReads {
		t.Fatalf("reads of the durable sent = %d, want more than %d: a start goes on only once the durable it made has a leader", sends, leaderlessReads)
	}
	if waited := logs.recordsWithMsg(t, "envoy nats durable has no leader yet, waiting"); len(waited) != 1 {
		t.Fatalf("the wait for the leader logged %v, want one line, at its first miss", waited)
	}
}

func TestASwitchOfTheRetentionKeepsWhatWasWrittenWhileItsReadWasLost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		write     func(*nats.StreamConfig)
		uncovered int
	}{
		{"by a newer build", func(stream *nats.StreamConfig) {
			stream.Metadata[streamGenerationKey] = strconv.Itoa(streamConfigGeneration + 1)
			stream.MaxAge += time.Hour
			stream.Subjects = append(stream.Subjects, "notifications.newer.>")
		}, 0},
		{"by hand, a subject that no durable covers", func(stream *nats.StreamConfig) {
			stream.Subjects = append(stream.Subjects, "notifications.handmade.>")
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireSwitchKeepsWhatWasWritten(t, row.write, row.uncovered)
		})
	}
}

func requireSwitchKeepsWhatWasWritten(t *testing.T, write func(*nats.StreamConfig), uncovered int) {
	t.Helper()
	start := time.Now()
	fake := clocktest.New(start)
	_, uri := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("CONSUMER.INFO", Stream, RetentionDurable))
	logs := captureLogs()
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t, WithReplicas(1), WithInterestRetention(true), WithClock(fake), WithLogger(logs.logger))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(client.Close)
	_, js := setUpJetStream(t, uri)

	relay.Arm(1)
	held := holdRetention(client)
	awaitSent(t, relay, 1, "the switch's read of the retention durable, which the relay drops")
	written := readStream(t, js, Stream).Config
	write(&written)
	if _, err := js.UpdateStream(&written); err != nil {
		t.Fatalf("write the stream while the switch waits: %v", err)
	}
	moveToUnlessEnded(t, fake, start.Add(firstReadLimit), "the lost read's limit", held.ended)
	requireRetentionHeld(t, held, logs)
	got := readStream(t, js, Stream).Config
	generation, want := MetadataGeneration(got.Metadata, streamGenerationKey), MetadataGeneration(written.Metadata, streamGenerationKey)
	if generation != want || got.MaxAge != written.MaxAge || got.Retention != written.Retention || !slices.Equal(got.Subjects, written.Subjects) {
		t.Fatalf("the stream after the switch is generation %d with max age %s, %s retention and subjects %v, want what was written: %d, %s, %s and %v",
			generation, got.MaxAge, got.Retention, got.Subjects, want, written.MaxAge, written.Retention, written.Subjects)
	}
	if warned := logs.recordsWithMsg(t, "envoy nats stream retention not switched: no retention durable covers these subjects of the stream"); len(warned) != uncovered {
		t.Fatalf("the switch logged %v, want %d lines on subjects that no durable covers", warned, uncovered)
	}
}

func TestTheRetentionSwitchKeepsABatchSettingEnabledWhileItWaits(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	uri, conn, js := ownServer(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("CONSUMER.INFO", Stream, RetentionDurable))
	logs := captureLogs()
	client := startOwning(t, relay.URL(), WithReplicas(1), WithInterestRetention(true), WithClock(fake), WithLogger(logs.logger))
	requireAllowsBatches(t, conn, "the initial stream setup", false)

	relay.Arm(1)
	held := holdRetention(client)
	awaitSent(t, relay, 1, "the switch's read of the retention durable, which the relay drops")
	setStreamAllowsBatches(t, conn, true)
	requireAllowsBatches(t, conn, "the write during the lost read", true)
	moveToUnlessEnded(t, fake, start.Add(firstReadLimit), "the lost read's limit", held.ended)
	requireRetentionHeld(t, held, logs)

	if retention := readStream(t, js, Stream).Config.Retention; retention != nats.InterestPolicy {
		t.Fatalf("the stream uses %s retention, want interest", retention)
	}
	requireAllowsBatches(t, conn, "the switch of retention", true)
}

func TestTheRetentionDurableKeepsCIReferencesAndReceiptsWithoutFollowers(t *testing.T) {
	t.Parallel()
	_, js := startClusterJetStream(t)
	cfg := *streamCfg
	cfg.Retention = nats.InterestPolicy
	cfg.Replicas = 1
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	durable := RetentionDurableConfig()
	if _, err := js.AddConsumer(Stream, &durable); err != nil {
		t.Fatalf("create the retention durable on the full stream: %v", err)
	}
	for _, subject := range []string{
		"notifications.github.example.repo.ci.workflow_job.completed",
		"notifications.github.example.repo.ci.receipt",
		"notifications.github.example.repo.ci.repair",
	} {
		ack, err := js.Publish(subject, []byte("ci metadata"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.GetMsg(Stream, ack.Sequence); err != nil {
			t.Errorf("read %s without a CI follower: %v", subject, err)
		}
	}
}

func TestNarrowingAThreeCopyInterestStreamRequiresNoCountingConsumer(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	owner := startHoldingRetention(t, cluster, answered(t, WithReplicas(3), WithInterestRetention(true))...)
	const session = "ses_cluster_narrowing"
	const subject = "notifications.team.narrowed"
	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	var dropped []string
	consumers.SetNarrowed(func(_ string, topics []string, _ bool) { dropped = topics })
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, consumers.client.Connection().ConnectedUrl())
	t.Cleanup(conn.Close)
	creates := testnats.FollowConsumerCreates(t, conn, Stream)
	if _, err := consumers.Ensure(ctx, session, []string{subject}, 0); err != nil {
		t.Fatal(err)
	}
	if requests := creates.Take(t); len(requests) == 0 {
		t.Fatal("the observer missed the session's initial consumer create")
	}
	publishStored(t, owner, subject, "one")
	publishStored(t, owner, subject, "two")
	if _, err := consumers.UpdateFilter(ctx, session, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dropped, []string{subject}) {
		t.Fatalf("dropped subjects %v, want only %s", dropped, subject)
	}
	for _, request := range creates.Take(t) {
		if strings.HasPrefix(request.Subject, "$JS.API.CONSUMER.CREATE."+Stream+".p-") {
			t.Errorf("narrowing created a counting consumer: %s", request.Subject)
		}
	}
}

func TestInterestRetentionIsOptInAndDoesNotFightLimitsListeners(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	limits := startHoldingRetention(t, cluster, answered(t, WithReplicas(3), WithKeepInterval(testKeepInterval))...)
	js := cluster.JetStream(t)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.LimitsPolicy {
		t.Fatalf("default retention = %s, want limits", got)
	}
	if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
		t.Fatalf("the retention durable is missing before the switch: %v", err)
	}
	interest := startHoldingRetention(t, cluster, answered(t, WithReplicas(3), WithKeepInterval(testKeepInterval), WithInterestRetention(true))...)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.InterestPolicy {
		t.Fatalf("opted-in retention = %s, want interest", got)
	}
	keeperPasses(t, []*Client{limits, interest}, 4)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.InterestPolicy {
		t.Fatalf("retention after mixed settings = %s, want interest", got)
	}
}

type refusedRetentionRead struct {
	nats.JetStreamContext
	err error
}

func (js refusedRetentionRead) ConsumerInfo(string, string, ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return nil, js.err
}

func TestAnUncertainRefusalOfTheRetentionDurablesReadStartsNoRetentionBackoff(t *testing.T) {
	t.Parallel()
	read := jsAPI("CONSUMER.INFO", Stream, RetentionDurable)
	for _, row := range []struct {
		name      string
		refusal   error
		backedOff bool
	}{
		{"control: a definite refusal of the durable's read", grantRefusalOf(read), true},
		{"a refusal that can be another send's", uncertainRefusalOf(read), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := &Client{logger: captureLogs().logger}
			c.retention.enabled.Store(true)
			c.retention.confirmed.Store(true)
			ours, err := c.ensureRetentionDurableLogged(testwait.Context(t), plainCalls{refusedRetentionRead{err: row.refusal}}, &nats.StreamInfo{})
			if ours || (err == nil) != row.backedOff || (err != nil && !errors.Is(err, ErrPublishUncertain)) {
				t.Fatalf("the retention durable's read refused with %v answered %t, %v; want no error only for a definite refusal", row.refusal, ours, err)
			}
			if c.makesRetentionSteps() == row.backedOff {
				t.Fatalf("after the retention durable's read refused with %v the client makes retention steps: %t; want the backoff only for a definite refusal", row.refusal, c.makesRetentionSteps())
			}
		})
	}
}
