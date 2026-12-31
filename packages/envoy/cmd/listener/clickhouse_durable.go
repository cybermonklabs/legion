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
	JS() natsgo.JetStreamContext
}

func ensureClickHouseDurable(ctx context.Context, logger *slog.Logger, edge *edgeGrant, host bool, holds func(context.Context) (bool, error), client clickHouseDurableCreator) (asked, unread bool) {
	if edge != nil || host {
		return false, false
	}
	held, err := holds(ctx)
	if err != nil {
		logger.Warn("ClickHouse's durable was not created: the session consumers' grant could not be read at start; the next start tries again", "error", err)
		logClickHouseDurable(ctx, logger, "unknown", nil)
		return false, true
	}
	if !held {
		logClickHouseDurable(ctx, logger, "refused", nil)
		return false, false
	}
	_ = client.EnsureClickHouseDurable(ctx)
	logClickHouseDurable(ctx, logger, "held", client.JS())
	return true, false
}

func logClickHouseDurable(ctx context.Context, logger *slog.Logger, grant string, js natsgo.JetStreamContext) {
	var filters, takesPrivate, subjects, captured any = "unknown", "unknown", "unknown", "unknown"
	level := slog.LevelInfo
	if js != nil {
		info, err := js.ConsumerInfo(bus.Stream, bus.ClickHouseDurable, natsgo.Context(ctx))
		eventline.APIError("logClickHouseDurable", "CONSUMER.INFO", err)
		if err == nil {
			read := append([]string{}, info.Config.FilterSubjects...)
			if info.Config.FilterSubject != "" {
				read = append(read, info.Config.FilterSubject)
			}
			private := len(bus.DurablePrivateFilters(info.Config)) > 0
			filters, takesPrivate = read, private
			if private {
				level = slog.LevelWarn
			}
		}
		stream, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
		eventline.APIError("logClickHouseDurable", "STREAM.INFO", err)
		if err == nil {
			subjects = append([]string{}, stream.Config.Subjects...)
			captured = slices.ContainsFunc(stream.Config.Subjects, func(subject string) bool {
				return bus.SubjectContains(subject, contracts.PrivateSubject("*", contracts.DispatchRecordTopicPrefix+">"))
			})
		}
	}
	logger.Log(ctx, level, "ClickHouse's durable at listener start", "stream", bus.Stream, "durable", bus.ClickHouseDurable,
		"consumer_grant", grant, "filters", filters, "filters_take_private", takesPrivate,
		"stream_subjects", subjects, "private_record_lane_captured", captured)
}
