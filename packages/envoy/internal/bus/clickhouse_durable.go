package bus

import (
	"context"
	"errors"
	"fmt"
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

// ClickHouseDurableConfig is ClickHouse's durable as this build declares it: a pull consumer over
// every filter of clickHouseFilters, with explicit acknowledgements, from the stream's first
// message, replayed at once, with no delivery limit, at most 10,000 messages unacknowledged and
// 60 s for each acknowledgement. Its copies are the stream's. EnsureClickHouseDurable keeps only
// the filters the deployed stream carries, since nats-server refuses a filter the stream does not.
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

// carriedFilters is each filter of filters that a subject of the stream holds (SubjectContains),
// in filters' order.
func carriedFilters(filters, streamSubjects []string) []string {
	var carried []string
	for _, filter := range filters {
		if slices.ContainsFunc(streamSubjects, func(subject string) bool { return SubjectContains(subject, filter) }) {
			carried = append(carried, filter)
		}
	}
	return carried
}

// configFilters is every filter subject of a consumer's configuration, whichever field holds it.
func configFilters(cfg nats.ConsumerConfig) []string {
	filters := slices.Clone(cfg.FilterSubjects)
	if cfg.FilterSubject != "" {
		filters = append(filters, cfg.FilterSubject)
	}
	return filters
}

// EnsureClickHouseDurable keeps ClickHouse's durable on the stream reading every declared filter
// the deployed stream carries (ClickHouseDurableConfig, read against the stream's own subjects):
// it creates the durable when the stream has no consumer of its name, and adds to one that exists
// each such filter it lacks, so a filter whose subject the stream comes to carry later (a lane a
// later build adds) reaches the durable whichever build rolls out first. It adds and nothing else:
// it removes no filter, and changes no other setting, since changing what a reader's durable reads
// otherwise is an operator's step; each setting that still differs from the declaration is logged
// at WARN by name and left. Two listeners that find it absent together each send the create, and
// nats-server answers the second with the first's consumer when their configurations agree.
//
// A lane message the stream stores before the durable gains the lane's filter is lost to
// ClickHouse if ClickHouse pulls in between: nats-server moves a pull consumer past each message
// its filters do not match and does not move it back when a filter is added (v2.15.1 consumer.go,
// getNextMsg and updateConfig). A listener's start that reconciles the lane onto the stream calls
// this a few milliseconds later, before it delivers anything, so in a rollout no such message
// exists; and the keeper of a client WithClickHouseDurable names runs it again each period. So the
// window is from the stream's gaining the lane with no ensure that succeeds right after it (an
// ensure that failed, the start of a host's listener, which runs none, an operator's edit of the
// stream) to the next ensure that succeeds: one keeper period (defaultKeepInterval, 30 s) at most
// while a listener that ensures runs and its ensures succeed, longer only while none does.
//
// A failure is logged at WARN and returned, and the caller goes on: ClickHouse's reader is no
// part of delivery, and the keeper's next pass tries again. The listener that owns the stream and
// holds the session consumers' calls (natsgrant.Listener) calls it once its start has ensured the
// stream; its grant holds the stream's info and the durable's info, create and update. Each
// request is bounded by ctx and RequestTimeout.
func (c *Client) EnsureClickHouseDurable(ctx context.Context) error {
	return c.ensureClickHouseDurable(ctx, true)
}

// ensureClickHouseDurable is EnsureClickHouseDurable, logging the settings that differ from the
// declaration only when reportDifferences is set: a start sets it, and the keeper's pass, which
// would log the same line every period, does not.
func (c *Client) ensureClickHouseDurable(ctx context.Context, reportDifferences bool) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	js, logger := c.JS(), c.log()
	stream, err := js.StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		logger.Warn("ClickHouse's durable could not be ensured: the stream could not be read; the keeper's next pass tries again", "stream", Stream, "durable", ClickHouseDurable, "error", err)
		return err
	}
	want := ClickHouseDurableConfig()
	want.FilterSubjects = carriedFilters(want.FilterSubjects, stream.Config.Subjects)
	if len(want.FilterSubjects) == 0 {
		err := fmt.Errorf("the stream %s carries none of ClickHouse's filters %v", Stream, clickHouseFilters)
		logger.Warn("ClickHouse's durable could not be ensured: "+err.Error(), "stream", Stream, "durable", ClickHouseDurable)
		return err
	}
	info, err := js.ConsumerInfo(Stream, ClickHouseDurable, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		if _, err = js.AddConsumer(Stream, &want, nats.Context(ctx)); err == nil {
			logger.Info("created ClickHouse's durable", "stream", Stream, "durable", ClickHouseDurable, "filters", want.FilterSubjects)
			return nil
		}
	}
	if err != nil {
		logger.Warn("ClickHouse's durable could not be read or created; the keeper's next pass tries again", "stream", Stream, "durable", ClickHouseDurable, "error", err)
		return err
	}
	deployed := info.Config
	have := configFilters(deployed)
	var added []string
	for _, filter := range want.FilterSubjects {
		if !slices.Contains(have, filter) {
			added = append(added, filter)
		}
	}
	if len(added) > 0 {
		updated := deployed
		updated.FilterSubject, updated.FilterSubjects = "", slices.Concat(have, added)
		changed, err := js.UpdateConsumer(Stream, &updated, nats.Context(ctx))
		if err != nil {
			logger.Warn("the filters the stream now carries could not be added to ClickHouse's durable; the keeper's next pass tries again", "stream", Stream, "durable", ClickHouseDurable, "added", added, "error", err)
			return err
		}
		logger.Info("added to ClickHouse's durable the filters the stream now carries", "stream", Stream, "durable", ClickHouseDurable, "added", added)
		deployed = changed.Config
	}
	if differs := clickHouseDurableDifferences(deployed, want); reportDifferences && len(differs) > 0 {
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
	filters := configFilters(deployed)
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
