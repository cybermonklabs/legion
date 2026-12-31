package bus

import (
	"errors"
	"fmt"
	"slices"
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

func TestAnUnansweredCreateOfTheRetentionDurableIsSentAgainAndTheStartGoesOnWithinOneTry(t *testing.T) {
	t.Parallel()
	url, _, js := ownServer(t)
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, url, jsAPI("CONSUMER.CREATE", Stream, RetentionDurable))
	_, held := heldKeeper()
	client := startOwning(t, relay.URL(), held, WithClock(fake), WithStartHangGuard(startHangGuard))
	AwaitClientTimers(t, client, fake)
	idle := fake.Armed()

	relay.Arm(1)
	holding := runCall(func() (struct{}, error) {
		client.HoldRetention()
		return struct{}{}, nil
	})
	awaitSent(t, relay, 1, "the start's first create of the retention durable, which the relay drops")
	waits := clocktest.ArmedSince(idle, fake.Armed())
	if len(waits) == 0 {
		t.Fatal("the start waits for the lost create with no end armed on its clock")
	}
	fake.Set(waits[0])
	testwait.Receive(t, "the start to go on once the first end of its wait for the lost create passed", holding.done)

	if took := fake.Now().Sub(start); took > retentionCreateTry {
		t.Fatalf("a start whose first create of %s drew no answer went on after %s, want it within one try, %s", RetentionDurable, took, retentionCreateTry)
	}
	if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
		t.Fatalf("the retention durable %s after the start: %v", RetentionDurable, err)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("creates of %s sent = %d, want 2: the lost one and the one that made it", RetentionDurable, sends)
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
	if err := consumers.UpdateFilter(ctx, session, nil); err != nil {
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
