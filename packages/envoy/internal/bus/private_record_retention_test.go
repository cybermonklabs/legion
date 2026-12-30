package bus

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPrivateRecordExpansionEstablishesItsKeeperBeforeTheStream(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	previous := slices.DeleteFunc(slices.Clone(streamCarriedSubjects), func(subject string) bool { return subject == privateRecordFilter })
	oldKeeper := RetentionDurableConfig()
	oldKeeper.Durable = RetentionDurableName(streamConfigGeneration - 1)
	oldKeeper.FilterSubjects = slices.Clone(previous)
	stored := interestStreamOfGeneration(t, js, interestStream{generation: streamConfigGeneration - 1, replicas: 1, subjects: previous}, oldKeeper)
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
	create := "$JS.API.CONSUMER.CREATE." + Stream + "." + RetentionDurable
	update := "$JS.API.STREAM.UPDATE." + Stream
	var order []string
	testwait.Until(t, "the private record keeper create and stream expansion", func() ([]string, bool) {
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
		t.Fatalf("stream expanded before its keeper existed: %v", order)
	}
	for _, subject := range []string{
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
	} {
		ack, err := js.Publish(subject, []byte(subject))
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, ack.Sequence)
	}
	requireStored(t, js, stored)
	keeper, err := js.ConsumerInfo(Stream, RetentionDurable)
	if err != nil || !slices.Contains(keeper.Config.FilterSubjects, privateRecordFilter) {
		t.Fatalf("upgraded keeper: %+v, %v", keeper, err)
	}
	newer := readStream(t, js, Stream).Config
	newer.Metadata = stampGeneration(newer.Metadata)
	newer.Metadata[streamGenerationKey] = strconv.Itoa(streamConfigGeneration + 1)
	if _, err := js.UpdateStream(&newer); err != nil {
		t.Fatal(err)
	}
	startOnCluster(t, cluster, answered(t, withRetentionDurable(), WithInterestRetention(true))...)
	if generation := readStream(t, js, Stream).Config.Metadata[streamGenerationKey]; generation != newer.Metadata[streamGenerationKey] {
		t.Fatalf("an older owner stamped generation %q over the newer %q", generation, newer.Metadata[streamGenerationKey])
	}
	if got := readStream(t, js, Stream).Config.Subjects; !slices.Contains(got, privateRecordFilter) || slices.ContainsFunc(got, func(s string) bool {
		return s == "private.>" || strings.HasPrefix(s, "private.*.notifications.dispatch.issue.")
	}) {
		t.Fatalf("an older owner changed or widened the private record family: %v", got)
	}
	requireStored(t, js, stored)
}
