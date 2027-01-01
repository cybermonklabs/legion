package main

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/roleholder"
)

const refusalExceptionBound = 64 << 10

func publishRefusalException(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, result roles.Resolution) {
	reason := string(result.State)
	if !roleholder.IsNoHolderReason(reason) {
		return
	}
	if !cfg.edge.publishesException(item) {
		cfg.edge.withhold(cfg.logger, item, reason)
		return
	}
	report, ok := newExceptionReport(cfg, reportKindRefusal, item, reason, result.Holder, refusalExceptionBound, nil)
	if !ok {
		return
	}
	cfg.reports.start(context.Background(), report, func() {})
}
