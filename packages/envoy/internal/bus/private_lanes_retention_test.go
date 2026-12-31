package bus

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheKeeperOfThePrivateLanesExistsBeforeTheStreamTakesThem(t *testing.T) {
	t.Parallel()
	isPrivate := func(subject string) bool { return strings.HasPrefix(subject, contracts.PrivatePrefix) }
	private := []string{
		"private.*.notifications.dispatch.issue.>",
		"private.*.notifications.dispatch.project.>",
		"private.*.notifications.dispatch.document.>",
		"private.*.notifications.dispatch.record.>",
		"private.*.notifications.legion.wake",
	}
	const before, own = 10, 11
	const keeperName = "keep-to-max-age-g11"
	if RetentionDurable != keeperName {
		t.Fatalf("the keeper is %s, want %s: every listener of a lower generation must leave the stream that carries the private lanes alone", RetentionDurable, keeperName)
	}
	cluster, js := startClusterJetStream(t)
	previous := slices.DeleteFunc(slices.Clone(streamCarriedSubjects), isPrivate)
	if len(previous)+len(private) != len(streamCarriedSubjects) {
		t.Fatalf("the stream carries %q, want the %d private lanes %q among them and no other", streamCarriedSubjects, len(private), private)
	}
	oldKeeper := RetentionDurableConfig()
	oldKeeper.Durable = RetentionDurableName(before)
	oldKeeper.FilterSubjects = slices.Clone(previous)
	stored := interestStreamOfGeneration(t, js, interestStream{generation: before, replicas: 1, subjects: previous}, oldKeeper)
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
	create := "$JS.API.CONSUMER.CREATE." + Stream + "." + keeperName
	update := "$JS.API.STREAM.UPDATE." + Stream
	var order []string
	testwait.Until(t, "the create of the private lanes' keeper and the stream's update", func() ([]string, bool) {
		for {
			select {
			case message := <-requests:
				order = append(order, message.Subject)
				continue
			default:
			}
			break
		}
		return order, slices.Contains(order, create) && slices.Contains(order, update)
	})
	if slices.Index(order, create) > slices.Index(order, update) {
		t.Fatalf("the stream took the private lanes before their keeper existed: %v", order)
	}
	for _, subject := range []string{
		"private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated",
		"private.BB.notifications.dispatch.project.BB.project.updated",
		"private.BB.notifications.dispatch.document.BB.design.artifact.version",
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
		"private.BB.notifications.legion.wake",
	} {
		ack, err := js.Publish(subject, []byte(subject))
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, ack.Sequence)
	}
	requireStored(t, js, stored)
	if stamped := readStream(t, js, Stream).Config.Metadata[streamGenerationKey]; stamped != strconv.Itoa(own) {
		t.Fatalf("the stream that carries the private lanes is stamped generation %q, want %d", stamped, own)
	}
	keeper, err := js.ConsumerInfo(Stream, keeperName)
	if err != nil {
		t.Fatalf("read the keeper: %v", err)
	}
	if kept := slices.DeleteFunc(slices.Clone(keeper.Config.FilterSubjects), func(subject string) bool { return !isPrivate(subject) }); !slices.Equal(kept, private) {
		t.Fatalf("the keeper keeps the private subjects %q, want %q", kept, private)
	}
	newer := readStream(t, js, Stream).Config
	newer.Metadata = stampGeneration(newer.Metadata)
	newer.Metadata[streamGenerationKey] = strconv.Itoa(own + 1)
	if _, err := js.UpdateStream(&newer); err != nil {
		t.Fatal(err)
	}
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
	if carried := slices.DeleteFunc(readStream(t, js, Stream).Config.Subjects, func(subject string) bool { return !isPrivate(subject) }); !slices.Equal(carried, private) {
		t.Fatalf("after an older owner's start the stream carries the private subjects %q, want %q", carried, private)
	}
	requireStored(t, js, stored)
}
