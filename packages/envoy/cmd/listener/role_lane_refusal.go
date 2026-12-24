package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/roleholder"
)

const refusalExceptionBound = 64 << 10

func publishRefusalException(client *bus.Client, logger *logging.Logger, edge *edgeGrant, item contracts.Envelope, result roles.Resolution) {
	reason := string(result.State)
	if !roleholder.IsNoHolderReason(reason) {
		return
	}
	if !edge.publishesException(item) {
		edge.withhold(logger, item, reason)
		return
	}
	exception, err := deliveryExceptionEnvelope(item, reason, result.Holder, refusalExceptionBound)
	if err != nil {
		logger.Error(exceptionPublishFailedLine, slog.String("error", err.Error()), slog.String("topic", item.Topic))
		return
	}
	go func() {
		if err := client.Publish(exception); err != nil {
			logger.Error(exceptionPublishFailedLine, slog.String("error", err.Error()), slog.String("topic", item.Topic))
		}
	}()
}
