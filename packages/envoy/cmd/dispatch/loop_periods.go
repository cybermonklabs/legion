//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
//envoyboundary:allow import github.com/sjawhar/envoy/internal/mergestate dispatch://INFRA-7349
package main

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/pace"
)

const missingStoreLogEvery = time.Minute

type dispatchPeriods struct {
	keep                   time.Duration
	streamSubjects         time.Duration
	streamPresence         time.Duration
	ciReconcile            time.Duration
	ciVerify               time.Duration
	redelivery             time.Duration
	deliveryReconcile      time.Duration
	windowReconcile        time.Duration
	settlementResume       time.Duration
	gitHubRatePublish      time.Duration
	privateProjects        time.Duration
	mergeStateReader       time.Duration
	recordWatchLastRetry   time.Duration
	revisionWatchLastRetry time.Duration
	keptExpiry             time.Duration
	missingStoreLog        time.Duration
	retryMax               time.Duration
	ciReconcileBound       time.Duration
	deliveryReconcileBound time.Duration
}

func (boot *bootConfig) loopPeriods() dispatchPeriods {
	capped := func(period time.Duration) time.Duration { return pace.Capped(boot.PeriodCap, period) }
	override := func(period time.Duration) time.Duration {
		if boot.PeriodCap == 0 && boot.LeaseInterval == 0 {
			return 0
		}
		return capped(cmp.Or(boot.LeaseInterval, period))
	}
	ciReconcile := cmp.Or(boot.CIReconcileInterval, cireconcile.Interval)
	deliveryReconcile := cmp.Or(boot.DeliveryReconcileInterval, delivery.ReconcileInterval)
	return dispatchPeriods{
		keep:                   capped(cmp.Or(boot.StreamKeepPeriod, bus.DefaultKeepInterval)),
		streamSubjects:         capped(bus.StreamSubjectsRefresh),
		streamPresence:         capped(streamFollowEvery),
		ciReconcile:            capped(ciReconcile),
		ciVerify:               override(cireconcile.VerifyInterval),
		redelivery:             capped(cmp.Or(boot.RedeliveryInterval, redeliver.Interval)),
		deliveryReconcile:      capped(deliveryReconcile),
		windowReconcile:        override(delivery.WindowReconcileInterval),
		settlementResume:       capped(cmp.Or(boot.SettlementResumePeriod, boot.LeaseInterval, docs.SettlementResumeInterval)),
		gitHubRatePublish:      capped(cmp.Or(boot.GitHubRatePublishPeriod, githubrateevents.Interval)),
		privateProjects:        capped(privateprojects.Interval),
		mergeStateReader:       capped(mergestate.PassInterval),
		recordWatchLastRetry:   capped(delivery.RecordWatchLastRetry),
		revisionWatchLastRetry: capped(cistore.RevisionsLastRetry),
		keptExpiry:             capped(outbox.KeptExpiryReadEvery),
		missingStoreLog:        capped(missingStoreLogEvery),
		retryMax:               capped(retry.MaxDelay),
		ciReconcileBound:       ciReconcile,
		deliveryReconcileBound: deliveryReconcile,
	}
}

func (periods dispatchPeriods) timeDeliveryReconcile(reconcile *delivery.Reconcile) *delivery.Reconcile {
	reconcile.PassTimeout = periods.deliveryReconcileBound
	return reconcile.TickEvery(periods.deliveryReconcile)
}

func logPeriodCap(logger *slog.Logger, limit time.Duration) {
	if limit > 0 {
		logger.Warn("dispatch: "+periodCapSetting+" is set, a test setting that no deployment sets: each periodic loop that can send a NATS JetStream request and each retry of the outbox and the delivery relay runs at most this long apart", "cap", limit.String())
	}
}
