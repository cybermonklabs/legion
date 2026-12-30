package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

const privateRecordFilter = contracts.PrivatePrefix + "*." + contracts.DispatchRecordTopicPrefix + ">"

var clickHouseFilters = []string{
	DispatchTopicPrefix + ">",
	privateRecordFilter,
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
		logger.Warn("ClickHouse's durable differs from this build's declaration; only its private record filter is added", "stream", Stream, "durable", ClickHouseDurable, "differs", differs)
	}
	return nil
}

// MigrateClickHousePrivateRecordFilter expands the existing ClickHouse durable in place before
// private records are first published, because updating filters cannot recover messages the old
// filter already scanned past.
func (c *Client) MigrateClickHousePrivateRecordFilter(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	js, err := jetstream.New(c.Conn, c.jetStreamOptions()...)
	if err != nil {
		return err
	}
	consumer, err := js.Consumer(ctx, Stream, ClickHouseDurable)
	if err != nil {
		return fmt.Errorf("read ClickHouse's durable before its private record migration: %w", err)
	}
	before := consumer.CachedInfo()
	filters := slices.Clone(before.Config.FilterSubjects)
	if before.Config.FilterSubject != "" {
		filters = append(filters, before.Config.FilterSubject)
	}
	if len(filters) == 0 || slices.ContainsFunc(filters, func(filter string) bool { return SubjectContains(filter, privateRecordFilter) }) {
		return nil
	}
	for _, filter := range filters {
		if subjectsOverlap(filter, privateRecordFilter) && !SubjectContains(privateRecordFilter, filter) {
			return fmt.Errorf("ClickHouse's durable filter %q crosses %q; adding the record family without widening another private family is not possible", filter, privateRecordFilter)
		}
	}
	config := before.Config
	config.Metadata = OwnMetadata(before.Config.Metadata, 0)
	config.FilterSubject = ""
	config.FilterSubjects = slices.DeleteFunc(slices.Clone(filters), func(filter string) bool { return SubjectContains(privateRecordFilter, filter) })
	config.FilterSubjects = append(config.FilterSubjects, privateRecordFilter)
	updated, err := js.UpdateConsumer(ctx, Stream, config)
	if err != nil {
		return fmt.Errorf("add private records to ClickHouse's durable in place: %w", err)
	}
	after, err := updated.Info(ctx)
	if err != nil {
		return fmt.Errorf("read back ClickHouse's private record migration: %w", err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Consumer < before.AckFloor.Consumer || after.AckFloor.Stream < before.AckFloor.Stream {
		return fmt.Errorf("ClickHouse's private record migration changed the durable identity or decreased its acknowledgement floor")
	}
	settings, unchanged := after.Config, before.Config
	settings.FilterSubject, settings.FilterSubjects = unchanged.FilterSubject, unchanged.FilterSubjects
	settings.Metadata, unchanged.Metadata = OwnMetadata(settings.Metadata, 0), OwnMetadata(unchanged.Metadata, 0)
	if !reflect.DeepEqual(settings, unchanged) {
		return fmt.Errorf("ClickHouse's private record migration changed non-filter settings: before %+v, after %+v", before.Config, after.Config)
	}
	coverage := slices.Clone(after.Config.FilterSubjects)
	if after.Config.FilterSubject != "" {
		coverage = append(coverage, after.Config.FilterSubject)
	}
	if len(coverage) > 0 {
		for _, filter := range append(filters, privateRecordFilter) {
			if !slices.ContainsFunc(coverage, func(pattern string) bool { return SubjectContains(pattern, filter) }) {
				return fmt.Errorf("ClickHouse's private record migration read back filters %q that do not cover %q", coverage, filter)
			}
		}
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
	eventline.APIError("Client.createClickHouseDurable", "CONSUMER.CREATE", err)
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
