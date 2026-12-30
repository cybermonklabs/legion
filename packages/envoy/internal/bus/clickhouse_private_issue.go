package bus

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

func (c *Client) MigrateClickHousePrivateIssueFilter(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	js, err := jetstream.New(c.Conn, c.jetStreamOptions()...)
	if err != nil {
		return err
	}
	consumer, err := js.Consumer(ctx, Stream, ClickHouseDurable)
	eventline.APIError("Client.MigrateClickHousePrivateIssueFilter", "CONSUMER.INFO", err)
	if err != nil {
		return fmt.Errorf("read ClickHouse's durable before its private issue migration: %w", err)
	}
	before := consumer.CachedInfo()
	filters := slices.Clone(before.Config.FilterSubjects)
	if before.Config.FilterSubject != "" {
		filters = append(filters, before.Config.FilterSubject)
	}
	const family = contracts.PrivateDispatchIssueSubjects
	if len(filters) == 0 || slices.ContainsFunc(filters, func(filter string) bool { return SubjectContains(filter, family) }) {
		return nil
	}
	for _, filter := range filters {
		if subjectsOverlap(filter, family) && !SubjectContains(family, filter) {
			return fmt.Errorf("ClickHouse's durable filter %q crosses %q; adding private issues would widen another private family", filter, family)
		}
	}
	config := before.Config
	config.Metadata = OwnMetadata(before.Config.Metadata, 0)
	config.FilterSubject = ""
	config.FilterSubjects = slices.DeleteFunc(slices.Clone(filters), func(filter string) bool { return SubjectContains(family, filter) })
	config.FilterSubjects = append(config.FilterSubjects, family)
	updated, err := js.UpdateConsumer(ctx, Stream, config)
	eventline.APIError("Client.MigrateClickHousePrivateIssueFilter", "CONSUMER.CREATE", err)
	if err != nil {
		return fmt.Errorf("add private issues to ClickHouse's durable in place: %w", err)
	}
	after, err := updated.Info(ctx)
	eventline.APIError("Client.MigrateClickHousePrivateIssueFilter", "CONSUMER.INFO", err)
	if err != nil {
		return fmt.Errorf("read back ClickHouse's private issue migration: %w", err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Consumer < before.AckFloor.Consumer || after.AckFloor.Stream < before.AckFloor.Stream {
		return fmt.Errorf("ClickHouse's private issue migration changed the durable identity or decreased its acknowledgement floor")
	}
	settings, unchanged := after.Config, before.Config
	settings.FilterSubject, settings.FilterSubjects = unchanged.FilterSubject, unchanged.FilterSubjects
	settings.Metadata, unchanged.Metadata = OwnMetadata(settings.Metadata, 0), OwnMetadata(unchanged.Metadata, 0)
	if !reflect.DeepEqual(settings, unchanged) {
		return fmt.Errorf("ClickHouse's private issue migration changed non-filter settings")
	}
	coverage := slices.Clone(after.Config.FilterSubjects)
	if after.Config.FilterSubject != "" {
		coverage = append(coverage, after.Config.FilterSubject)
	}
	if len(coverage) > 0 {
		for _, filter := range append(filters, family) {
			if !slices.ContainsFunc(coverage, func(pattern string) bool { return SubjectContains(pattern, filter) }) {
				return fmt.Errorf("ClickHouse's private issue migration read back filters %q that do not cover %q", coverage, filter)
			}
		}
	}
	return nil
}
