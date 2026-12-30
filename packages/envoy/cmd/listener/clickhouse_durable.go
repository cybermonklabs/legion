package main

import (
	"context"
	"log/slog"
	"slices"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

type clickHouseDurableCreator interface {
	EnsureClickHouseDurable(ctx context.Context) error
	MigrateClickHousePrivateIssueFilter(ctx context.Context) error
	JS() natsgo.JetStreamContext
}

func ensureClickHouseDurable(ctx context.Context, logger *slog.Logger, edge *edgeGrant, host bool, holds func(context.Context) (bool, error), client clickHouseDurableCreator) (asked, unread bool) {
	if edge != nil || host {
		return false, false
	}
	var filters any = "unknown"
	var subjects any = "unknown"
	var captured any = "unknown"
	grant := "unknown"
	defer func() {
		if grant == "held" {
			info, err := client.JS().ConsumerInfo(bus.Stream, bus.ClickHouseDurable, natsgo.Context(ctx))
			eventline.APIError("ensureClickHouseDurable", "CONSUMER.INFO", err)
			if err == nil {
				read := append([]string{}, info.Config.FilterSubjects...)
				if info.Config.FilterSubject != "" {
					read = append(read, info.Config.FilterSubject)
				}
				filters = read
			}
			stream, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
			eventline.APIError("ensureClickHouseDurable", "STREAM.INFO", err)
			if err == nil {
				subjects = append([]string{}, stream.Config.Subjects...)
				captured = slices.ContainsFunc(stream.Config.Subjects, func(subject string) bool {
					return bus.SubjectContains(subject, contracts.PrivateDispatchRecordSubjects)
				})
			}
		}
		logger.Info("ClickHouse's durable at listener start", "stream", bus.Stream, "durable", bus.ClickHouseDurable,
			"consumer_grant", grant, "filters", filters, "stream_subjects", subjects, "private_record_lane_captured", captured)
	}()
	held, err := holds(ctx)
	if err != nil {
		logger.Warn("ClickHouse's durable was not created: the session consumers' grant could not be read at start; the next start tries again", "error", err)
		return false, true
	}
	if !held {
		grant = "refused"
		return false, false
	}
	grant = "held"
	if err := client.EnsureClickHouseDurable(ctx); err != nil {
		return true, true
	}
	if err := client.MigrateClickHousePrivateIssueFilter(ctx); err != nil {
		logger.Warn("ClickHouse's private issue filter could not be migrated; the next start tries again", "error", err)
		return true, true
	}
	return true, false
}
