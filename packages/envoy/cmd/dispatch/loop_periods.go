//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/mergestate dispatch://INFRA-7349
package main

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/mergestate"
)

// dispatchPeriods is the period of each periodic loop of the server that can send a NATS
// JetStream request, the ceiling of the CI record watch's retry and the ceiling of the outbox's
// retries. Every loop and retry reads its period here and nowhere else.
type dispatchPeriods struct {
	keep                 time.Duration
	streamSubjects       time.Duration
	streamPresence       time.Duration
	ciReconcile          time.Duration
	ciVerify             time.Duration
	redelivery           time.Duration
	deliveryReconcile    time.Duration
	windowReconcile      time.Duration
	settlementResume     time.Duration
	gitHubRatePublish    time.Duration
	privateProjects      time.Duration
	mergeStateReader     time.Duration
	recordWatchLastRetry time.Duration
	keptExpiry           time.Duration
	outboxRetryMax       time.Duration
}

// loopPeriods is each period of dispatchPeriods: production's or the test hook's that replaces
// it, or PeriodCap where that is longer. A PeriodCap of zero changes none.
func (boot *bootConfig) loopPeriods() dispatchPeriods {
	capped := func(period time.Duration) time.Duration {
		if boot.PeriodCap > 0 && period > boot.PeriodCap {
			return boot.PeriodCap
		}
		return period
	}
	return dispatchPeriods{
		keep:                 capped(cmp.Or(boot.StreamKeepPeriod, bus.DefaultKeepInterval)),
		streamSubjects:       capped(bus.StreamSubjectsRefresh),
		streamPresence:       capped(streamFollowEvery),
		ciReconcile:          capped(cmp.Or(boot.CIReconcileInterval, cireconcile.Interval)),
		ciVerify:             capped(cireconcile.VerifyInterval),
		redelivery:           capped(cmp.Or(boot.RedeliveryInterval, redeliver.Interval)),
		deliveryReconcile:    capped(cmp.Or(boot.DeliveryReconcileInterval, delivery.ReconcileInterval)),
		windowReconcile:      capped(delivery.WindowReconcileInterval),
		settlementResume:     capped(cmp.Or(boot.SettlementResumePeriod, docs.SettlementResumeInterval)),
		gitHubRatePublish:    capped(cmp.Or(boot.GitHubRatePublishPeriod, githubrateevents.Interval)),
		privateProjects:      capped(privateprojects.Interval),
		mergeStateReader:     capped(mergestate.PassInterval),
		recordWatchLastRetry: capped(delivery.RecordWatchLastRetry),
		keptExpiry:           capped(outbox.KeptExpiryReadEvery),
		outboxRetryMax:       capped(retry.MaxDelay),
	}
}

// ciReconcilePassTimeout bounds one pass of the legacy CI reconcile: the loop's production period
// or the test hook's that replaces it, never PeriodCap, which changes when loops run and no
// deadline.
func (boot *bootConfig) ciReconcilePassTimeout() time.Duration {
	return cmp.Or(boot.CIReconcileInterval, cireconcile.Interval)
}

// logPeriodCap warns once at start that periodCapSetting is set, since only a test sets it.
func logPeriodCap(limit time.Duration) {
	if limit > 0 {
		slog.Warn("dispatch: "+periodCapSetting+" is set, a test setting that no deployment sets: each periodic loop that can send a NATS JetStream request and each outbox retry runs at most this long apart", "cap", limit.String())
	}
}
