package bus

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The retention durable's filters are accepted on the stream's full subject list, and the control
// shows nats-server refuses one consumer's overlapping filters (error 10138).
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

// addressedLanesOnly is a retention durable narrowed to the addressed lanes: the agent and team
// inboxes and their exception lanes. A control: it does not cover a followed GitHub topic.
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

// A take-over deletes delivery-events and creates it again at its floor. The retention durable
// keeps the non-CI message the deleted consumer covered, so the re-created one delivers it. The
// controls show the durable is what keeps it: under limits retention it stays with no durable, and
// under interest retention it is lost with no durable or one narrowed to the addressed lanes. A CI
// copy that delivery-events alone covers is lost by the same delete.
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
			// docs/testing/a-request-after-a-delete-on-a-cluster.md: AddConsumer below reads the
			// name just deleted before it creates it.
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
			// On a cluster the create's answer and the consumer's pull subscription reach another
			// member over different routes, so a pull sent there can find no subscription yet. On the
			// consumer's leader the subscription is local and made before the answer.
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

// A client that has not confirmed this generation's retention durable leaves an interest stream
// that a lower generation stamped as it is, so no subject arrives before a durable covers it. Once
// HoldRetention makes its retention steps, as envoy-listener calls it for the session listener, it
// creates the durable and only then raises the stream; the hub sees the two requests in that order.
// The raise is a start's full ensure, not a keeper pass's add-only write: the older stream carries
// a narrower subject (notifications.legion.*.state) where this build carries notifications.legion.>,
// which overlaps it, and only the full ensure replaces it.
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
	if err := sniffer.FlushWithContext(testwait.Context(t)); err != nil {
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
	// The hub sent every request it got before the flush's answer, so the channel holds them all.
	if err := sniffer.FlushWithContext(testwait.Context(t)); err != nil {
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

// A CI copy no consumer covers is not stored: the retention durable does not cover CI copies.
func TestTheRetentionDurableDoesNotKeepCICopies(t *testing.T) {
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

// With no reader but the retention durable, a non-CI message is stored and leaves at MaxAge.
// Under interest retention nothing else removes it: no consumer acknowledges it and none is
// deleted.
func TestTheRetentionDurableKeepsANonCIMessageUntilMaxAge(t *testing.T) {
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
	durable := RetentionDurableConfig()
	if _, err := js.AddConsumer(Stream, &durable); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish("notifications.dispatch.issue.TEST-1.updated", []byte("event"))
	if err != nil {
		t.Fatal(err)
	}
	published := time.Now()
	// Near the age limit, three quarters of it, the message is still stored: nothing but MaxAge
	// removes it. A removal any time before that fails here.
	time.Sleep(time.Until(published.Add(cfg.MaxAge * 3 / 4)))
	if _, err := js.GetMsg(Stream, ack.Sequence); err != nil {
		t.Fatalf("non-CI message removed before MaxAge: %v", err)
	}
	testwait.Eventually(t, "message to expire at MaxAge", func() bool {
		_, err := js.GetMsg(Stream, ack.Sequence)
		return errors.Is(err, nats.ErrMsgNotFound)
	})
}

// A CI copy two readers cover stays until both acknowledge it, then leaves.
func TestACICopyLeavesAfterBothReadersAcknowledge(t *testing.T) {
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

// The passed-over count (pendingOn) makes a consumer of the stream's own copies: nats-server
// refuses a consumer with fewer copies than an interest stream has (server/consumer.go:776-784).
func TestThePassedOverCountWorksOnAThreeCopyInterestStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	owner := startOnCluster(t, cluster, answered(t, WithReplicas(3), withRetentionDurable(), WithInterestRetention(true))...)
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

// A listener without the setting creates the retention durable and leaves limits retention; one
// with it switches the stream, and the first one's keeper passes do not switch it back.
func TestInterestRetentionIsOptInAndDoesNotFightLimitsListeners(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	limits := startOnCluster(t, cluster, answered(t, WithReplicas(3), withRetentionDurable(), WithKeepInterval(testKeepInterval))...)
	js := cluster.JetStream(t)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.LimitsPolicy {
		t.Fatalf("default retention = %s, want limits", got)
	}
	if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
		t.Fatalf("the retention durable is missing before the switch: %v", err)
	}
	interest := startOnCluster(t, cluster, answered(t, WithReplicas(3), withRetentionDurable(), WithKeepInterval(testKeepInterval), WithInterestRetention(true))...)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.InterestPolicy {
		t.Fatalf("opted-in retention = %s, want interest", got)
	}
	keeperPasses(t, []*Client{limits, interest}, 4)
	if got := readStream(t, js, Stream).Config.Retention; got != nats.InterestPolicy {
		t.Fatalf("retention after mixed settings = %s, want interest", got)
	}
}
