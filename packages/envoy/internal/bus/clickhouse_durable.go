package bus

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
)

// clickHouseFilters are the subjects ClickHouse's durable reads (ClickHouseDurable): the subjects
// each owner publishes its own facts on, not the copies the listener fans out to recipients
// (notifications.agent.>, the kept lanes): Dispatch's lane, each Legion daemon's state and worker
// lanes, GitHub's deliveries, and the listener's record of a refused message's end.
var clickHouseFilters = []string{
	DispatchTopicPrefix + ">",
	NotificationTopicPrefix + "legion.*.state",
	NotificationTopicPrefix + "legion.*.worker",
	NotificationTopicPrefix + "github.>",
	NotificationTopicPrefix + "envoy.refused_message_end.>",
}

// ClickHouseFilters reports every filter subject ClickHouse's durable is declared with
// (clickHouseFilters), whether or not the stream carries it yet. Each call returns a fresh slice.
func ClickHouseFilters() []string {
	return slices.Clone(clickHouseFilters)
}

// ClickHouseDurableConfig is the configuration ClickHouse's durable is created with: a pull
// consumer with explicit acknowledgements, from the stream's first message, replayed at once, with
// no delivery limit, at most 10,000 messages unacknowledged and 60 s for each acknowledgement,
// filtering each of clickHouseFilters that a subject of the stream holds, since nats-server refuses
// a filter the stream does not carry. Its copies are the stream's.
func ClickHouseDurableConfig() nats.ConsumerConfig {
	var filters []string
	for _, filter := range clickHouseFilters {
		if slices.ContainsFunc(streamCarriedSubjects, func(subject string) bool { return SubjectContains(subject, filter) }) {
			filters = append(filters, filter)
		}
	}
	return nats.ConsumerConfig{
		Durable:        ClickHouseDurable,
		FilterSubjects: filters,
		AckPolicy:      nats.AckExplicitPolicy,
		DeliverPolicy:  nats.DeliverAllPolicy,
		ReplayPolicy:   nats.ReplayInstantPolicy,
		MaxDeliver:     -1,
		MaxAckPending:  10000,
		AckWait:        60 * time.Second,
	}
}

// EnsureClickHouseDurable creates ClickHouse's durable on the stream when the stream has no
// consumer of its name, and never changes one that exists: one that differs from
// ClickHouseDurableConfig is logged at WARN, naming each setting that differs, and left as it is,
// since changing what a reader's durable reads is an operator's step. Two listeners that find it
// absent together each send the create, and nats-server answers the second with the first's
// consumer when their configurations agree. A failure is logged at WARN and returned, and the
// caller goes on: ClickHouse's reader is no part of delivery, and the next start tries again. The
// listener that owns the stream calls it once its start has ensured the stream; its grant holds the
// durable's info and create (natsgrant.Listener's session consumer calls). Each request is bounded
// by ctx and RequestTimeout.
func (c *Client) EnsureClickHouseDurable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	js, logger, want := c.JS(), c.log(), ClickHouseDurableConfig()
	info, err := js.ConsumerInfo(Stream, ClickHouseDurable, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		if _, err = js.AddConsumer(Stream, &want, nats.Context(ctx)); err == nil {
			logger.Info("created ClickHouse's durable", "stream", Stream, "durable", ClickHouseDurable, "filters", want.FilterSubjects)
			return nil
		}
	}
	if err != nil {
		logger.Warn("ClickHouse's durable could not be read or created; the next start tries again", "stream", Stream, "durable", ClickHouseDurable, "error", err)
		return err
	}
	if differs := clickHouseDurableDifferences(info.Config, want); len(differs) > 0 {
		logger.Warn("ClickHouse's durable differs from this build's declaration and is left as it is", "stream", Stream, "durable", ClickHouseDurable, "differs", differs)
	}
	return nil
}

// clickHouseDurableDifferences names each setting of deployed, ClickHouse's durable as the server
// reports it, that differs from want: its filters (in any order), acknowledgement policy, delivery
// and replay policies, delivery limit, unacknowledged bound and acknowledgement wait. A pull
// consumer is one with no deliver subject.
func clickHouseDurableDifferences(deployed, want nats.ConsumerConfig) []string {
	var differs []string
	filters := slices.Clone(deployed.FilterSubjects)
	if deployed.FilterSubject != "" {
		filters = append(filters, deployed.FilterSubject)
	}
	slices.Sort(filters)
	wanted := slices.Sorted(slices.Values(want.FilterSubjects))
	for _, setting := range []struct {
		name string
		same bool
	}{
		{"filter_subjects", slices.Equal(filters, wanted)},
		{"deliver_subject", deployed.DeliverSubject == ""},
		{"ack_policy", deployed.AckPolicy == want.AckPolicy},
		{"deliver_policy", deployed.DeliverPolicy == want.DeliverPolicy},
		{"replay_policy", deployed.ReplayPolicy == want.ReplayPolicy},
		{"max_deliver", deployed.MaxDeliver == want.MaxDeliver},
		{"max_ack_pending", deployed.MaxAckPending == want.MaxAckPending},
		{"ack_wait", deployed.AckWait == want.AckWait},
	} {
		if !setting.same {
			differs = append(differs, setting.name)
		}
	}
	return differs
}
