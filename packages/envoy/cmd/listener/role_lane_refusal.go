package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/roleholder"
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
	cfg.reports.open(report)
	go cfg.reports.try(context.Background(), report)
}
