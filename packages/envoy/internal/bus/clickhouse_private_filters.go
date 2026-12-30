package bus

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

// MigrateClickHousePrivateFilters adds each private filter of ClickHouseFilters that ClickHouse's
// durable lacks, in one update in place, so that the durable keeps its position and its unread
// messages. It refuses, and changes nothing, where a filter of the durable takes only part of a
// missing one together with another family.
func (c *Client) MigrateClickHousePrivateFilters(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	js, err := jetstream.New(c.Conn, c.jetStreamOptions()...)
	if err != nil {
		return err
	}
	consumer, err := js.Consumer(ctx, Stream, ClickHouseDurable)
	if err != nil {
		return fmt.Errorf("read ClickHouse's durable before its private filter migration: %w", err)
	}
	before := consumer.CachedInfo()
	filters := slices.Clone(before.Config.FilterSubjects)
	if before.Config.FilterSubject != "" {
		filters = append(filters, before.Config.FilterSubject)
	}
	if len(filters) == 0 {
		return nil
	}
	missing := slices.DeleteFunc(ClickHouseFilters(), func(family string) bool {
		return !strings.HasPrefix(family, contracts.PrivatePrefix) ||
			slices.ContainsFunc(filters, func(filter string) bool { return SubjectContains(filter, family) })
	})
	if len(missing) == 0 {
		return nil
	}
	for _, family := range missing {
		for _, filter := range filters {
			if subjectsOverlap(filter, family) && !SubjectContains(family, filter) {
				return fmt.Errorf("ClickHouse's durable filter %q crosses %q; adding that family would widen another private family", filter, family)
			}
		}
	}
	config := before.Config
	config.Metadata = OwnMetadata(before.Config.Metadata, 0)
	config.FilterSubject = ""
	config.FilterSubjects = slices.DeleteFunc(slices.Clone(filters), func(filter string) bool {
		return slices.ContainsFunc(missing, func(family string) bool { return SubjectContains(family, filter) })
	})
	config.FilterSubjects = append(config.FilterSubjects, missing...)
	updated, err := js.UpdateConsumer(ctx, Stream, config)
	if err != nil {
		return fmt.Errorf("add %q to ClickHouse's durable in place: %w", missing, err)
	}
	after, err := updated.Info(ctx)
	if err != nil {
		return fmt.Errorf("read back ClickHouse's private filter migration: %w", err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Consumer < before.AckFloor.Consumer || after.AckFloor.Stream < before.AckFloor.Stream {
		return fmt.Errorf("ClickHouse's private filter migration changed the durable identity or decreased its acknowledgement floor")
	}
	settings, unchanged := after.Config, before.Config
	settings.FilterSubject, settings.FilterSubjects = unchanged.FilterSubject, unchanged.FilterSubjects
	settings.Metadata, unchanged.Metadata = OwnMetadata(settings.Metadata, 0), OwnMetadata(unchanged.Metadata, 0)
	if !reflect.DeepEqual(settings, unchanged) {
		return fmt.Errorf("ClickHouse's private filter migration changed non-filter settings")
	}
	coverage := slices.Clone(after.Config.FilterSubjects)
	if after.Config.FilterSubject != "" {
		coverage = append(coverage, after.Config.FilterSubject)
	}
	if len(coverage) > 0 {
		for _, filter := range slices.Concat(filters, missing) {
			if !slices.ContainsFunc(coverage, func(pattern string) bool { return SubjectContains(pattern, filter) }) {
				return fmt.Errorf("ClickHouse's private filter migration read back filters %q that do not cover %q", coverage, filter)
			}
		}
	}
	return nil
}
