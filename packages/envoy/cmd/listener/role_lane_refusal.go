package main

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/roleholder"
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
