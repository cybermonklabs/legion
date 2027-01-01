package bus

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestACandidateStoredFromItsFamilysCreateNeedsNoCorrection(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	js, err := jetstream.New(owner.Connection(), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	session := "ses_defaults"
	filters := SessionConsumerFilters(SessionOwnSubjects(session), []string{contracts.LegacyAgentSubject(session)})
	unset := func(name string) jetstream.ConsumerConfig {
		return jetstream.ConsumerConfig{
			Durable:       name,
			DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
			OptStartSeq:   1,
			AckPolicy:     jetstream.AckExplicitPolicy,
			MaxAckPending: 64,
			FilterSubject: "notifications.delivery.defaults",
			Metadata:      map[string]string{consumernames.LogicalMetadataKey: "delivery-defaults"},
		}
	}
	for _, c := range []struct {
		name    string
		create  jetstream.ConsumerConfig
		stored  func(*jetstream.ConsumerConfig)
		changed bool
	}{
		{name: "the session family's create", create: consumers.freshConfig("session~DEFAULTS", session, 1, filters, 0)},
		{name: "a durable's create that leaves the defaulted settings unset", create: unset("delivery-defaults~A")},
		{name: "a candidate stored with max deliver 5, which the create leaves unset", create: unset("delivery-defaults~B"),
			stored: func(c *jetstream.ConsumerConfig) { c.MaxDeliver = 5 }, changed: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			made := c.create
			if c.stored != nil {
				c.stored(&made)
			}
			if _, err := js.CreateConsumer(ctx, Stream, made); err != nil {
				t.Fatal(err)
			}
			info, err := consumers.client.consumerInfo(ctx, made.Durable)
			if err != nil {
				t.Fatal(err)
			}
			next, changed := CorrectedConfig(info.Config, c.create)
			if changed != c.changed {
				t.Fatalf("CorrectedConfig of %s as the server stored it = changed %t, want %t:\nstored %+v\nnext   %+v", made.Durable, changed, c.changed, info.Config, next)
			}
			if c.changed && next.MaxDeliver != -1 {
				t.Fatalf("the correction writes max deliver %d, want the server's default -1", next.MaxDeliver)
			}
		})
	}
}
