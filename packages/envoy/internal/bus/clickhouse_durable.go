package bus

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

// clickHouseFilters are the subjects ClickHouse's durable reads (ClickHouseDurable): the subjects
// each owner publishes its own facts on, not the copies the listener fans out to recipients
// (notifications.agent.>, the kept lanes): Dispatch's lane, each Legion daemon's state and worker
// lanes, GitHub's deliveries, the listener's record of a refused message's end, and each program's
// GitHub API use (contracts.GithubRateTopicPrefix).
var clickHouseFilters = []string{
	DispatchTopicPrefix + ">",
	NotificationTopicPrefix + "legion.*.state",
	NotificationTopicPrefix + "legion.*.worker",
	NotificationTopicPrefix + "github.>",
	NotificationTopicPrefix + "envoy.refused_message_end.>",
	contracts.GithubRateTopicPrefix + ">",
}

// ClickHouseFilters reports every filter subject ClickHouse's durable is declared with
// (clickHouseFilters), whether or not the stream carries it yet. Each call returns a fresh slice.
func ClickHouseFilters() []string {
	return slices.Clone(clickHouseFilters)
}

// ClickHouseDurableConfig is ClickHouse's durable as this build declares it: a pull consumer over
// every filter of clickHouseFilters, with explicit acknowledgements, from the stream's first
// message, replayed at once, with no delivery limit, at most 10,000 messages unacknowledged and
// 60 s for each acknowledgement. Its copies are the stream's. nats-server takes a filter whose
// lane the stream does not carry yet, and delivers that lane once the stream carries it (v2.15.1,
// v2.15.4), so the durable names every filter from its first create.
func ClickHouseDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:        ClickHouseDurable,
		FilterSubjects: ClickHouseFilters(),
		AckPolicy:      nats.AckExplicitPolicy,
		DeliverPolicy:  nats.DeliverAllPolicy,
		ReplayPolicy:   nats.ReplayInstantPolicy,
		MaxDeliver:     -1,
		MaxAckPending:  10000,
		AckWait:        60 * time.Second,
	}
}

// EnsureClickHouseDurable creates ClickHouse's durable (ClickHouseDurableConfig) when the stream
// has no consumer of its name, and never updates one that exists: one that differs from the
// declaration is logged at WARN, naming each setting that differs, and left as it is, since
// changing what a reader's durable reads is an operator's step. The create carries action create
// (createClickHouseDurable), so one that meets a durable another listener or an operator made
// after this start's read changes nothing: two listeners that create together each get the
// durable, as both carry this build's declaration, and a durable of another configuration is
// read again and logged as one that differs. A failure is logged at WARN and returned, and the
// caller goes on: ClickHouse's reader is no part of delivery, and the next start tries again. The
// listener whose NATS user holds the session consumers' calls (natsgrant.Listener) calls it once
// at its start; that grant holds the durable's info and create. Each request is bounded by ctx
// and RequestTimeout.
func (c *Client) EnsureClickHouseDurable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	js, logger, want := c.JS(), c.log(), ClickHouseDurableConfig()
	info, err := js.ConsumerInfo(Stream, ClickHouseDurable, nats.Context(ctx))
	eventline.APIError("Client.EnsureClickHouseDurable", "CONSUMER.INFO", err)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		err = c.createClickHouseDurable(ctx, want)
		if err == nil {
			logger.Info("created ClickHouse's durable", "stream", Stream, "durable", ClickHouseDurable, "filters", want.FilterSubjects)
			return nil
		}
		if errors.Is(err, jetstream.ErrConsumerExists) {
			info, err = js.ConsumerInfo(Stream, ClickHouseDurable, nats.Context(ctx))
			eventline.APIError("Client.EnsureClickHouseDurable", "CONSUMER.INFO", err)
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

// createClickHouseDurable sends the create of ClickHouse's durable with action create, as
// topology's apply makes a consumer (internal/topology, makeConsumer): the server makes the
// durable when the stream has none of its name, answers with it when one of its name holds the
// same configuration, and refuses with jetstream.ErrConsumerExists, changing nothing, when one
// holds another. nats.go's AddConsumer decides on its own read and then sends a create with no
// action, which the server takes as an update of a durable made after that read. The declaration
// goes over as its JSON, the API's configuration in both packages' types.
func (c *Client) createClickHouseDurable(ctx context.Context, want nats.ConsumerConfig) error {
	body, err := json.Marshal(want)
	if err != nil {
		return err
	}
	var config jetstream.ConsumerConfig
	if err := json.Unmarshal(body, &config); err != nil {
		return err
	}
	js, err := jetstream.New(c.Conn, c.jetStreamOptions()...)
	if err != nil {
		return err
	}
	_, err = js.CreateConsumer(ctx, Stream, config)
	eventline.APIError("Client.createClickHouseDurable", "CONSUMER.CREATE", err)
	return err
}

// clickHouseDurableDifferences names each setting of deployed, ClickHouse's durable as the server
// reports it, that differs from want: its filters (in any order, whichever field holds them),
// acknowledgement policy, delivery and replay policies, delivery limit, unacknowledged bound and
// acknowledgement wait. A pull consumer is one with no deliver subject.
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
