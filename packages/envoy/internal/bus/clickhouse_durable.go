package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

var clickHouseFilters = []string{
	DispatchTopicPrefix + ">",
	NotificationTopicPrefix + "legion.*.state",
	NotificationTopicPrefix + "legion.*.worker",
	NotificationTopicPrefix + "github.>",
	NotificationTopicPrefix + "envoy.refused_message_end.>",
	contracts.GithubRateTopicPrefix + ">",
}

func ClickHouseFilters() []string {
	return slices.Clone(clickHouseFilters)
}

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

// ClickHouseDurableCovers verifies that the existing copier's filters cover the given subject pattern.
func (c *Client) ClickHouseDurableCovers(ctx context.Context, pattern string) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	info, err := c.JS().ConsumerInfo(Stream, ClickHouseDurable, nats.Context(ctx))
	if err != nil {
		return fmt.Errorf("read the event store copier: %w", err)
	}
	filter, filters := info.Config.FilterSubject, info.Config.FilterSubjects
	if filter == "" && len(filters) == 0 || contracts.FilterCovers(filter, pattern) ||
		slices.ContainsFunc(filters, func(filter string) bool { return contracts.FilterCovers(filter, pattern) }) {
		return nil
	}
	return fmt.Errorf("the event store copier does not read %s", pattern)
}

func (c *Client) EnsureClickHouseDurable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	js, logger, want := c.JS(), c.log(), ClickHouseDurableConfig()
	info, err := js.ConsumerInfo(Stream, ClickHouseDurable, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		err = c.createClickHouseDurable(ctx, want)
		if err == nil {
			logger.Info("created ClickHouse's durable", "stream", Stream, "durable", ClickHouseDurable, "filters", want.FilterSubjects)
			return nil
		}
		if errors.Is(err, jetstream.ErrConsumerExists) {
			info, err = js.ConsumerInfo(Stream, ClickHouseDurable, nats.Context(ctx))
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
	return err
}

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
